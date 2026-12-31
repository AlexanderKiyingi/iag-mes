package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-mes/backend/internal/store"
)

func (a *API) ListPlants(c *gin.Context) {
	items, err := a.Store.ListPlants(c.Request.Context())
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// PatchPlant corrects a factory: its location, its name, whether it is still
// active. Every field is optional, so moving a pin does not blank an address.
func (a *API) PatchPlant(c *gin.Context) {
	var body store.PlantPatch
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	item, err := a.Store.UpdatePlant(c.Request.Context(), c.Param("code"), body)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (a *API) CreatePlant(c *gin.Context) {
	var body store.Plant
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	item, err := a.Store.CreatePlant(c.Request.Context(), body)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusCreated, item)
}

func (a *API) GetPlant(c *gin.Context) {
	item, err := a.Store.GetPlantByCode(c.Request.Context(), c.Param("code"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (a *API) ListSections(c *gin.Context) {
	items, err := a.Store.ListSections(c.Request.Context(), c.Query("plant"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (a *API) CreateSection(c *gin.Context) {
	var body store.Section
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	item, err := a.Store.CreateSection(c.Request.Context(), c.Param("code"), body)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusCreated, item)
}

// PatchSection corrects a shop floor: its name, its line type. The code is
// fixed — it is half the natural key and machines are projected onto it.
func (a *API) PatchSection(c *gin.Context) {
	var body store.SectionPatch
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	item, err := a.Store.UpdateSection(c.Request.Context(), c.Param("code"), c.Param("section"), body)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (a *API) ListAssets(c *gin.Context) {
	items, err := a.Store.ListAssets(c.Request.Context(), store.AssetFilter{
		PlantCode: c.Query("plant"),
		Category:  c.Query("category"),
		Status:    c.Query("status"),
	})
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": len(items)})
}

func (a *API) GetAsset(c *gin.Context) {
	item, err := a.Store.GetAssetByTag(c.Request.Context(), c.Param("tag"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (a *API) CreateAsset(c *gin.Context) {
	var body struct {
		SectionID uuid.UUID `json:"section_id" binding:"required"`
		store.Asset
	}
	if err := bindJSONCoerced(c, &body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// mes_assets CHECKs both columns. A client defaulting its machine form to
	// "Active" — not a status this column has ever had — got a 500 and three
	// retries of a request that could not succeed.
	status, ok := store.Canonical(store.AssetStatuses, body.Status)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "status must be one of: " + store.Allowed(store.AssetStatuses),
		})
		return
	}
	body.Status = status
	criticality, ok := store.Canonical(store.AssetCriticalities, body.Criticality)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "criticality must be one of: " + store.Allowed(store.AssetCriticalities),
		})
		return
	}
	body.Criticality = criticality
	if !a.fromFinanceAsset(c, &body.Asset) {
		return
	}
	item, err := a.Store.CreateAsset(c.Request.Context(), body.SectionID, body.Asset)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusCreated, item)
}

// DeleteAsset removes a machine that never should have existed.
//
// A machine that has run is retired (PATCH status=retired, migration 012); the
// store refuses a delete that would orphan history and names what is holding
// it, which writeStoreError returns as a 409 with that reason.
// DeletePlant removes a factory with nothing in it.
//
// The store counts what the factory still holds -- shop floors and shift
// patterns by key, technicians, shift logs, KPI snapshots and energy readings
// by code -- and names them, which writeStoreError returns as a 409.
// DeleteWorkOrder, DeleteDowntimeEvent, DeletePMSchedule and
// DeleteEnergyReading remove a record that should never have been written.
//
// Completing, rejecting or cancelling is how work that happened is corrected;
// these are for work that did not -- a probe, a test, a reading typed against
// the wrong machine. While such a row exists the machine it names cannot be
// removed, so the noise is load-bearing.
func (a *API) DeleteWorkOrder(c *gin.Context) {
	if err := a.Store.DeleteWorkOrder(c.Request.Context(), c.Param("num")); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (a *API) DeleteDowntimeEvent(c *gin.Context) {
	if err := a.Store.DeleteDowntimeEvent(c.Request.Context(), c.Param("id")); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (a *API) DeletePMSchedule(c *gin.Context) {
	if err := a.Store.DeletePMSchedule(c.Request.Context(), c.Param("id")); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// DeleteFaultReport removes a fault report nobody has acted on yet.
func (a *API) DeleteFaultReport(c *gin.Context) {
	if err := a.Store.DeleteFaultReport(c.Request.Context(), c.Param("id")); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// DeletePMTemplate removes a maintenance procedure no schedule or open job uses.
func (a *API) DeletePMTemplate(c *gin.Context) {
	if err := a.Store.DeletePMTemplate(c.Request.Context(), c.Param("id")); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (a *API) DeleteEnergyReading(c *gin.Context) {
	if err := a.Store.DeleteEnergyReading(c.Request.Context(), c.Param("id")); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// PlantDeletePermission is the one permission that may delete a factory. It is
// Finance's, not MES's: the mes-admin and mes-supervisor bundles grant every
// mes.* codename, so a mes.* name would hand factory deletes to maintenance.
const PlantDeletePermission = "finance.delete_factory"

// DeletePlant removes an empty factory. Finance only; see the route.
func (a *API) DeletePlant(c *gin.Context) {
	if err := a.Store.DeletePlant(c.Request.Context(), c.Param("code")); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// DeleteSection removes a shop floor with no machines on it.
func (a *API) DeleteSection(c *gin.Context) {
	if err := a.Store.DeleteSection(c.Request.Context(), c.Param("code"), c.Param("section")); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (a *API) DeleteAsset(c *gin.Context) {
	if err := a.Store.DeleteAsset(c.Request.Context(), c.Param("tag")); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (a *API) PatchAsset(c *gin.Context) {
	var patch store.AssetPatch
	if err := bindJSONCoerced(c, &patch); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if patch.Status != nil {
		status, ok := store.Canonical(store.AssetStatuses, *patch.Status)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "status must be one of: " + store.Allowed(store.AssetStatuses),
			})
			return
		}
		patch.Status = &status
	}
	if patch.Criticality != nil {
		criticality, ok := store.Canonical(store.AssetCriticalities, *patch.Criticality)
		if !ok || criticality == "" {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "criticality must be one of: " + store.Allowed(store.AssetCriticalities),
			})
			return
		}
		patch.Criticality = &criticality
	}
	item, err := a.Store.PatchAsset(c.Request.Context(), c.Param("tag"), patch)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}
