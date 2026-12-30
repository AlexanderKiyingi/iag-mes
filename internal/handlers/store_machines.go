package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"

	appmw "iag-mes/backend/internal/middleware"
)

// StoreMachines serves GET /assets/from-stores: machines Stores has handed over
// that are not registered yet.
func (a *API) StoreMachines(c *gin.Context) {
	items, err := a.Store.StoreMachines(c.Request.Context())
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// DismissStoreMachine serves POST /assets/from-stores/:tag/dismiss.
func (a *API) DismissStoreMachine(c *gin.Context) {
	var in struct {
		Reason string `json:"reason"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON"})
		return
	}
	if err := a.Store.DismissStoreMachine(c.Request.Context(), c.Param("tag"), in.Reason, appmw.ActorName(c)); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
