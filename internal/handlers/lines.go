package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"

	appmw "iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/store"
)

// ListLines serves GET /lines?plant=. `removed` names the lines that are gone.
func (a *API) ListLines(c *gin.Context) {
	items, err := a.Store.ListLines(c.Request.Context(), c.Query("plant"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	removed, err := a.Store.RemovedLines(c.Request.Context(), c.Query("plant"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": len(items), "removed": removed})
}

// GetLine serves GET /lines/:code.
func (a *API) GetLine(c *gin.Context) {
	line, err := a.Store.GetLine(c.Request.Context(), c.Param("code"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, line)
}

// SaveLine serves POST /lines and PUT /lines/:code. The body is the whole line;
// a PUT names the version it was made from.
func (a *API) SaveLine(c *gin.Context) {
	var in store.LineInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON"})
		return
	}
	line, err := a.Store.SaveLine(c.Request.Context(), c.Param("code"), in, appmw.ActorName(c))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	status := http.StatusOK
	if c.Param("code") == "" {
		status = http.StatusCreated
	}
	c.JSON(status, line)
}

// DeleteLine serves DELETE /lines/:code.
func (a *API) DeleteLine(c *gin.Context) {
	if err := a.Store.DeleteLine(c.Request.Context(), c.Param("code"), appmw.ActorName(c)); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
