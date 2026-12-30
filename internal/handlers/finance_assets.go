package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"iag-mes/backend/internal/clients"
	"iag-mes/backend/internal/store"
)

// FinanceAssets is Finance's fixed-asset list, read only.
type FinanceAssets interface {
	ListFixedAssets(ctx context.Context) ([]clients.FixedAsset, error)
	GetFixedAsset(ctx context.Context, ref string) (*clients.FixedAsset, error)
}

const (
	msgFinanceOff  = "Finance is not connected to Maintenance (UPSTREAM_FINANCE), so its asset list cannot be read"
	msgFinanceDown = "Finance's asset list could not be read, so the machine was not saved. Try again in a moment."
	msgAssetNeeded = "Pick the machine from Finance's asset list. If it is not there, ask Finance to register it first."
)

// FinanceAssetOptions serves GET /assets/finance-options: the assets a new
// machine can be registered from. Read with this service's own sign-in, so the
// people here need no finance permission and never see a cost.
func (a *API) FinanceAssetOptions(c *gin.Context) {
	if a.Finance == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": msgFinanceOff})
		return
	}
	assets, err := a.Finance.ListFixedAssets(c.Request.Context())
	if err != nil {
		slog.Error("finance asset list", "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "Finance's asset list could not be read. Try again in a moment."})
		return
	}
	taken, err := a.Store.RegisteredAssetRefs(c.Request.Context())
	if err != nil {
		writeStoreError(c, err)
		return
	}
	items := []gin.H{}
	for _, f := range assets {
		if taken[f.AssetRef] {
			continue
		}
		items = append(items, gin.H{"asset_ref": f.AssetRef, "description": f.Description, "category": f.Category, "status": f.Status})
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "required": a.Cfg != nil && a.Cfg.MachinesRequireFinanceAsset})
}

// fromFinanceAsset checks the asset a new machine names and takes the machine's
// tag from it. It answers the request and returns false when the machine
// cannot be saved.
func (a *API) fromFinanceAsset(c *gin.Context, m *store.Asset) bool {
	ref := ""
	if m.FinanceAssetRef != nil {
		ref = strings.TrimSpace(*m.FinanceAssetRef)
	}
	if ref == "" {
		m.FinanceAssetRef = nil
		if a.Cfg != nil && a.Cfg.MachinesRequireFinanceAsset {
			c.JSON(http.StatusBadRequest, gin.H{"error": msgAssetNeeded})
			return false
		}
		return true
	}
	if a.Finance == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": msgFinanceOff})
		return false
	}
	f, err := a.Finance.GetFixedAsset(c.Request.Context(), ref)
	if err != nil {
		slog.Error("finance asset lookup", "ref", ref, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": msgFinanceDown})
		return false
	}
	if f == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Finance has no asset " + ref + ". Pick one from the list."})
		return false
	}
	if f.Status != "active" && f.Status != "under_construction" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Asset " + ref + " is " + strings.ReplaceAll(f.Status, "_", " ") + " in Finance, so it cannot be registered as a machine."})
		return false
	}
	// One tag for the machine everywhere.
	m.FinanceAssetRef, m.Tag = &ref, ref
	if strings.TrimSpace(m.Name) == "" {
		m.Name = f.Description
	}
	return true
}
