package handlers

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-mes/backend/internal/clients"
	appmw "iag-mes/backend/internal/middleware"
)

// FinanceClaimPermissions admit the people who say which asset a machine is:
// Finance's own permissions, the ones that register a fixed asset there.
// Neither is held by Maintenance, so whoever suggests cannot also confirm.
var FinanceClaimPermissions = []string{"finance.run_depreciation", "finance.change_ledger"}

// heldAsset reads an asset from Finance and refuses one that cannot be a
// machine. It answers the request and returns nil when it is refused.
func (a *API) heldAsset(c *gin.Context, ref string) *clients.FixedAsset {
	if a.Finance == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": msgFinanceOff})
		return nil
	}
	f, err := a.Finance.GetFixedAsset(c.Request.Context(), ref)
	if err != nil {
		slog.Error("finance asset lookup", "ref", ref, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": msgFinanceDown})
		return nil
	}
	if f == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Finance has no asset " + ref + ". Pick one from the list."})
		return nil
	}
	if f.Status != "active" && f.Status != "under_construction" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Asset " + ref + " is " + strings.ReplaceAll(f.Status, "_", " ") + " in Finance, so it cannot be registered as a machine."})
		return nil
	}
	return f
}

// SuggestFinanceAsset serves POST /assets/:tag/finance-claim {asset_ref}.
func (a *API) SuggestFinanceAsset(c *gin.Context) {
	var in struct {
		AssetRef string `json:"asset_ref"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON"})
		return
	}
	ref := strings.TrimSpace(in.AssetRef)
	if ref == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Pick the asset from Finance's list."})
		return
	}
	f := a.heldAsset(c, ref)
	if f == nil {
		return
	}
	tag := c.Param("tag")
	if err := a.Store.SuggestFinanceAsset(c.Request.Context(), tag, ref, f.Description, appmw.ActorName(c)); err != nil {
		writeStoreError(c, err)
		return
	}
	m, err := a.Store.GetAssetByTag(c.Request.Context(), tag)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusCreated, m)
}

// WithdrawFinanceAsset serves DELETE /assets/:tag/finance-claim.
func (a *API) WithdrawFinanceAsset(c *gin.Context) {
	if err := a.Store.WithdrawFinanceAsset(c.Request.Context(), c.Param("tag"), appmw.ActorName(c)); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// FinanceClaims serves GET /finance-claims: the machines Finance has no asset
// for, with what Maintenance suggested.
func (a *API) FinanceClaims(c *gin.Context) {
	items, err := a.Store.UnlinkedMachines(c.Request.Context())
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func claimID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
	}
	return id, err == nil
}

// ConfirmFinanceClaim serves POST /finance-claims/:id/confirm. The asset is
// read again: it may have been disposed of since it was suggested.
func (a *API) ConfirmFinanceClaim(c *gin.Context) {
	id, ok := claimID(c)
	if !ok {
		return
	}
	ref, err := a.Store.WaitingClaimRef(c.Request.Context(), id)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	if a.heldAsset(c, ref) == nil {
		return
	}
	m, err := a.Store.ConfirmFinanceClaim(c.Request.Context(), id, appmw.ActorName(c))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"tag": m.Tag, "name": m.Name, "finance_asset_ref": m.FinanceAssetRef})
}

// RefuseFinanceClaim serves POST /finance-claims/:id/refuse {reason}.
func (a *API) RefuseFinanceClaim(c *gin.Context) {
	id, ok := claimID(c)
	if !ok {
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON"})
		return
	}
	if err := a.Store.RefuseFinanceClaim(c.Request.Context(), id, in.Reason, appmw.ActorName(c)); err != nil {
		writeStoreError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
