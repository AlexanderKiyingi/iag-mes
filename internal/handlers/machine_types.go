package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"iag-mes/backend/internal/store"
)

// ListMachineTypes serves GET /machine-types, switched-off ones included.
func (a *API) ListMachineTypes(c *gin.Context) {
	items, err := a.Store.ListMachineTypes(c.Request.Context())
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": len(items)})
}

// SaveMachineType serves POST /machine-types and PATCH /machine-types/:name.
func (a *API) SaveMachineType(c *gin.Context) {
	var in store.MachineTypeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON"})
		return
	}
	if err := a.Store.SaveMachineType(c.Request.Context(), c.Param("name"), in); err != nil {
		writeStoreError(c, err)
		return
	}
	a.ListMachineTypes(c)
}
