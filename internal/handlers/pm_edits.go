package handlers

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	appmw "iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/store"
)

// PatchPMTemplate edits a template in place. The Maintenance app's PM
// Templates screen had create and read only, so a wrong interval or a missing
// checklist step meant a second template and re-pointing every schedule.
func (a *API) PatchPMTemplate(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	var patch store.PMTemplatePatch
	if err := bindJSONCoerced(c, &patch); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// 0 is "by running hours alone"; the store refuses it on a procedure
	// without them.
	if patch.IntervalDays != nil && *patch.IntervalDays < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "interval_days can't be below 0"})
		return
	}
	if patch.Name != nil && strings.TrimSpace(*patch.Name) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name cannot be blank"})
		return
	}
	item, err := a.Store.PatchPMTemplate(c.Request.Context(), id, patch)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// PatchPMSchedule reschedules one machine's next service.
func (a *API) PatchPMSchedule(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	var patch store.PMSchedulePatch
	if err := c.ShouldBindJSON(&patch); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if patch.NextDueAt == nil && patch.Paused == nil && len(patch.Attrs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "send next_due_at (RFC3339), paused or attrs"})
		return
	}
	item, err := a.Store.PatchPMSchedule(c.Request.Context(), id, patch)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// RaiseServiceJob raises a schedule's next job now, as that schedule's job.
func (a *API) RaiseServiceJob(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	var body store.ServiceJob
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}
	item, err := a.Store.RaiseServiceJob(c.Request.Context(), id, body, appmw.ActorName(c))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusCreated, item)
}
