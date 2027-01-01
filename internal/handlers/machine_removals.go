package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"

	appmw "iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/store"
)

// RemovalDecidePermission is the supervisor's: whoever approves work decides
// whether a machine leaves the register.
const RemovalDecidePermission = "mes.approve_work_order"

func person(c *gin.Context) store.Person {
	p := store.Person{Name: appmw.ActorName(c)}
	if claims, ok := appmw.PlatformClaims(c); ok && claims != nil {
		p.ID = claims.Subject
	}
	return p
}

// MachineRemovals serves GET /machine-removals?tag=&status=. may_decide says
// whether the caller can answer that request.
func (a *API) MachineRemovals(c *gin.Context) {
	items, err := a.Store.MachineRemovals(c.Request.Context(), c.Query("tag"), c.Query("status"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	claims, ok := appmw.PlatformClaims(c)
	holds := ok && claims != nil && (claims.IsSuperuser || claims.HasPermission(RemovalDecidePermission))
	type item struct {
		store.MachineRemoval
		MayDecide bool `json:"may_decide"`
	}
	out := make([]item, 0, len(items))
	for _, r := range items {
		out = append(out, item{r, holds && r.Status == "waiting" && r.RequestedByID != claims.Subject})
	}
	c.JSON(http.StatusOK, gin.H{"items": out})
}

// RequestMachineRemoval serves POST /assets/:tag/removal {reason}.
func (a *API) RequestMachineRemoval(c *gin.Context) {
	var in struct {
		Reason string `json:"reason"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON"})
		return
	}
	r, err := a.Store.RequestMachineRemoval(c.Request.Context(), c.Param("tag"), in.Reason, person(c))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusCreated, r)
}

// decideRemoval serves POST /machine-removals/:id/approve and /refuse {note}.
func (a *API) decideRemoval(approve bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := claimID(c)
		if !ok {
			return
		}
		var in struct {
			Note string `json:"note"`
		}
		if c.Request.ContentLength != 0 {
			if err := c.ShouldBindJSON(&in); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON"})
				return
			}
		}
		r, err := a.Store.DecideMachineRemoval(c.Request.Context(), id, approve, in.Note, person(c))
		if err != nil {
			writeStoreError(c, err)
			return
		}
		c.JSON(http.StatusOK, r)
	}
}

// WithdrawMachineRemoval serves DELETE /machine-removals/:id.
func (a *API) WithdrawMachineRemoval(c *gin.Context) {
	id, ok := claimID(c)
	if !ok {
		return
	}
	if err := a.Store.WithdrawMachineRemoval(c.Request.Context(), id, person(c)); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
