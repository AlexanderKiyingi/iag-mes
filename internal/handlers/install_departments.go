package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	appmw "iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/store"
)

// StoresDepartments is Stores' list of departments.
type StoresDepartments interface {
	Departments(ctx context.Context) ([]store.Department, error)
}

type installDepartmentsView struct {
	Departments []store.Department `json:"departments"`
	Source      string             `json:"source"` // "settings" or "default"
	UpdatedBy   string             `json:"updated_by"`
	UpdatedAt   *time.Time         `json:"updated_at"`
	// Options are Stores' departments to choose from; null when Stores could
	// not be read.
	Options []store.Department `json:"options"`
}

const msgStoresDown = "The list of departments could not be read from Stores. Try again in a moment."

func (a *API) storesDepartments(ctx context.Context) []store.Department {
	if a.StoresDepartments == nil {
		return nil
	}
	list, err := a.StoresDepartments.Departments(ctx)
	if err != nil {
		slog.Error("read Stores' departments", "err", err)
		return nil
	}
	return list
}

func (a *API) answerInstallDepartments(c *gin.Context, options []store.Department) {
	set, err := a.Store.GetInstallDepartments(c.Request.Context())
	if err != nil {
		writeStoreError(c, err)
		return
	}
	v := installDepartmentsView{Departments: set.Departments, Source: "default", UpdatedBy: set.UpdatedBy, UpdatedAt: set.UpdatedAt, Options: options}
	if set.Saved {
		v.Source = "settings"
	}
	c.JSON(http.StatusOK, v)
}

// GetInstallDepartments serves GET /settings/install-departments.
func (a *API) GetInstallDepartments(c *gin.Context) {
	a.answerInstallDepartments(c, a.storesDepartments(c.Request.Context()))
}

// SetInstallDepartments serves PUT /settings/install-departments
// {"departments": ["MAINT"]}: codes from Stores' list. An empty list turns the
// step off, and needs nothing from Stores.
func (a *API) SetInstallDepartments(c *gin.Context) {
	var in struct {
		Departments *[]string `json:"departments"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.Departments == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "send the departments (an empty list turns it off)"})
		return
	}
	options := a.storesDepartments(c.Request.Context())
	if len(*in.Departments) > 0 && options == nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": msgStoresDown})
		return
	}
	byCode := map[string]store.Department{}
	for _, d := range options {
		byCode[strings.ToUpper(strings.TrimSpace(d.Code))] = d
	}
	chosen, seen := []store.Department{}, map[string]bool{}
	for _, code := range *in.Departments {
		key := strings.ToUpper(strings.TrimSpace(code))
		d, ok := byCode[key]
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Stores has no department " + strings.TrimSpace(code) + ". Choose from the list."})
			return
		}
		if !seen[key] {
			seen[key], chosen = true, append(chosen, d)
		}
	}
	if err := a.Store.SetInstallDepartments(c.Request.Context(), chosen, appmw.ActorName(c)); err != nil {
		writeStoreError(c, err)
		return
	}
	a.answerInstallDepartments(c, options)
}
