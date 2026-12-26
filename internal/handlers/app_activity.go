package handlers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	appmw "iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/store"
)

// appActor is the signed-in person; a service or an unsigned local run is nobody.
func appActor(c *gin.Context) store.AppActor {
	claims, ok := appmw.PlatformClaims(c)
	if !ok || !claims.IsUser() {
		return store.AppActor{}
	}
	return store.AppActor{ID: strings.TrimSpace(claims.Subject), Name: claims.Name, Email: claims.Email}
}

// RecordAppActivity — POST /activity: one change, or one error, as
// the Maintenance app reports it. Who did it comes from the token.
func (a *API) RecordAppActivity(c *gin.Context) {
	var body struct {
		Action      string         `json:"action"`
		Module      string         `json:"module"`
		Entity      string         `json:"entity"`
		RecordID    string         `json:"recordId"`
		RecordLabel string         `json:"recordLabel"`
		Details     string         `json:"details"`
		Meta        map[string]any `json:"meta"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "JSON object body required"})
		return
	}
	me := appActor(c)
	if me.ID == "" {
		c.JSON(http.StatusForbidden, gin.H{"error": "activity belongs to a signed-in person"})
		return
	}
	recorded, err := a.Store.RecordAppActivity(c.Request.Context(), me, store.AppActivityInput{
		Action: body.Action, Module: body.Module, Entity: body.Entity,
		RecordID: body.RecordID, RecordLabel: body.RecordLabel, Details: body.Details, Meta: body.Meta,
	})
	if err != nil {
		writeStoreError(c, err)
		return
	}
	status := http.StatusOK
	if recorded {
		status = http.StatusCreated
	}
	c.JSON(status, gin.H{"ok": true, "recorded": recorded})
}

// ListAppActivity — GET /activity: everyone's for an administrator
// (mes.admin.read), otherwise the caller's own.
func (a *API) ListAppActivity(c *gin.Context) {
	f := store.AppActivityFilter{
		Query: c.Query("q"), User: c.Query("user"), Module: c.Query("module"), Action: c.Query("action"),
	}
	f.Limit, _ = strconv.Atoi(c.Query("limit"))
	var err error
	if f.From, err = activityDay(c.Query("from"), false); err == nil {
		f.To, err = activityDay(c.Query("to"), true)
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from and to must be a date (2026-12-26) or an RFC3339 time"})
		return
	}
	if !appmw.HasPermission(c, "mes.admin.read") {
		me := appActor(c)
		if me.ID == "" {
			c.JSON(http.StatusOK, gin.H{"ok": true, "data": []store.AppActivity{}})
			return
		}
		f.ActorID = me.ID
	}
	items, err := a.Store.ListAppActivity(c.Request.Context(), f)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": items})
}

// businessZone is Kampala: a day picked in the log is a day there, not in UTC.
var businessZone = time.FixedZone("EAT", 3*60*60)

// activityDay reads a day or a time. A day used as the end takes in that whole day.
func activityDay(raw string, end bool) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if d, err := time.ParseInLocation("2006-01-02", raw, businessZone); err == nil {
		if end {
			d = d.AddDate(0, 0, 1)
		}
		return &d, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, err
	}
	return &t, nil
}
