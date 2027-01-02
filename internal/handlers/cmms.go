package handlers

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	appmw "iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/store"
)

func (a *API) ListWorkOrders(c *gin.Context) {
	items, err := a.Store.ListWorkOrdersOfType(c.Request.Context(), c.Query("status"), strings.TrimSpace(c.Query("wo_type")), queryLimit(c), queryOffset(c))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (a *API) GetWorkOrder(c *gin.Context) {
	item, err := a.Store.GetWorkOrder(c.Request.Context(), c.Param("num"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (a *API) CreateWorkOrder(c *gin.Context) {
	var body store.WorkOrder
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// Both columns are CHECK-constrained and the INSERT passes them through
	// with only an empty-string fallback. The Production app's status set
	// differed from this one in case alone, so every option it offered was
	// refused by the column and surfaced as a 500.
	// Assigned back, not just checked: writing the caller's spelling of a
	// value we accepted case-insensitively would fail the CHECK anyway.
	status, ok := store.Canonical(store.WorkOrderStatuses, body.Status)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "status must be one of: " + store.Allowed(store.WorkOrderStatuses),
		})
		return
	}
	body.Status = status
	// Work orders are maintenance's: raised in the maintenance app, against a
	// machine. The Production app used to file its batch records here as
	// wo_type "production"; production is recorded on its own runs now. The
	// rows already filed stay readable (GET /work-orders?wo_type=production).
	if store.IsProductionWorkOrderType(body.WOType) {
		c.JSON(http.StatusConflict, gin.H{
			"error": "Work orders are raised in maintenance. Record production as a roast batch or packaging run in the Production app.",
		})
		return
	}
	priority, ok := store.Canonical(store.WorkOrderPriorities, body.Priority)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "priority must be one of: " + store.Allowed(store.WorkOrderPriorities),
		})
		return
	}
	body.Priority = priority
	if body.Status == "completed" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "raise the work order first, then complete it"})
		return
	}
	if err := store.CheckDecisionAttrs(nil, body.Attrs); err != nil {
		writeStoreError(c, err)
		return
	}
	// Who raised it — the approval rule's four eyes need to know.
	if body.Attrs == nil {
		body.Attrs = map[string]any{}
	}
	if err := a.Store.ResolveTeam(c.Request.Context(), body.Attrs); err != nil {
		writeStoreError(c, err)
		return
	}
	actor := appmw.ActorName(c)
	if _, ok := body.Attrs["raised_by"]; !ok {
		body.Attrs["raised_by"] = actor
	}
	// A commissioning job takes its acceptance tests from the template for
	// the machine's category (installation.go).
	if err := a.Store.PrepareInstallationWork(c.Request.Context(), &body); err != nil {
		writeStoreError(c, err)
		return
	}
	a.Store.ApplyApprovalRule(c.Request.Context(), &body, actor)
	// Work that needs approval cannot be raised as already started.
	if body.Status == "in_progress" && store.CheckStart(&body) != nil {
		body.Status = "open"
	}
	if body.Num == "" {
		num, err := a.Store.NextWorkOrderNum(c.Request.Context())
		if err != nil {
			writeStoreError(c, err)
			return
		}
		body.Num = num
	}
	item, err := a.Store.CreateWorkOrder(c.Request.Context(), body)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	a.Store.MarkInstallationStarted(c.Request.Context(), item)
	if appr, _ := item.Attrs["approval"].(map[string]any); appr != nil && appr["state"] == "pending" {
		a.askForApproval(c.Request.Context(), item, actor, "Raised by "+actor)
	}
	c.JSON(http.StatusCreated, item)
}

// askForApproval opens the approval walk and tells the approvers.
func (a *API) askForApproval(ctx context.Context, wo *store.WorkOrder, requester, why string) {
	a.startApprovalWalk(ctx, wo, requester)
	appr, _ := wo.Attrs["approval"].(map[string]any)
	a.Store.Notify(ctx, store.Notice{
		Audience: store.AudienceApprovals,
		Title:    wo.Num + " needs approval",
		Message:  fmt.Sprintf("%s on %s, estimated at %v (threshold %v). %s.", wo.Title, wo.AssetTag, appr["estimate"], appr["threshold"], why),
		Key:      wo.AssetTag,
	})
}

func (a *API) CompleteWorkOrder(c *gin.Context) {
	item, err := a.Store.CompleteWorkOrder(c.Request.Context(), c.Param("num"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (a *API) ListDowntimeEvents(c *gin.Context) {
	// ?state=scheduled is the planned board. Left out, the list is the live
	// downtime log and leaves planned stops out of it, which is what every
	// caller written before 013 expects.
	state := strings.ToLower(strings.TrimSpace(c.Query("state")))
	if state != "" && !slices.Contains(store.DowntimeStates, state) {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "state must be one of: " + strings.Join(store.DowntimeStates, ", "),
		})
		return
	}
	// ?from=&to= (RFC 3339) is everything that stopped in that time.
	if c.Query("from") != "" || c.Query("to") != "" {
		from, err1 := time.Parse(time.RFC3339, c.Query("from"))
		to, err2 := time.Parse(time.RFC3339, c.Query("to"))
		if err1 != nil || err2 != nil || !to.After(from) || to.Sub(from) > 63*24*time.Hour {
			c.JSON(http.StatusBadRequest, gin.H{"error": "from and to must be times, at most two months apart"})
			return
		}
		items, err := a.Store.ListDowntimeBetween(c.Request.Context(), from, to)
		if err != nil {
			writeStoreError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
		return
	}
	items, err := a.Store.ListDowntimeEvents(c.Request.Context(), c.Query("asset"), state, queryLimit(c), queryOffset(c))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// StartDowntimeEvent turns a planned stop into one that is happening now.
func (a *API) StartDowntimeEvent(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad id"})
		return
	}
	item, err := a.Store.StartDowntimeEvent(c.Request.Context(), id)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// CancelDowntimeEvent drops a plan that will not now happen.
func (a *API) CancelDowntimeEvent(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad id"})
		return
	}
	item, err := a.Store.CancelDowntimeEvent(c.Request.Context(), id)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (a *API) CreateDowntimeEvent(c *gin.Context) {
	var body store.DowntimeEvent
	if err := bindJSONCoerced(c, &body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// A stoppage that ended before it started is a typo, and stored it would
	// make every duration computed from these columns negative.
	if body.EndedAt != nil && !body.StartedAt.IsZero() && body.EndedAt.Before(body.StartedAt) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ended_at is before started_at"})
		return
	}
	item, err := a.Store.CreateDowntimeEvent(c.Request.Context(), body)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusCreated, item)
}

func (a *API) EndDowntimeEvent(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	item, err := a.Store.EndDowntimeEvent(c.Request.Context(), id)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (a *API) ListPMTemplates(c *gin.Context) {
	items, err := a.Store.ListPMTemplates(c.Request.Context())
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (a *API) ListPMSchedules(c *gin.Context) {
	items, err := a.Store.ListPMSchedules(c.Request.Context(), c.Query("asset"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	together, err := a.Store.ServicesDoneTogether(c.Request.Context())
	if err != nil {
		writeStoreError(c, err)
		return
	}
	for i := range items {
		if with, ok := together[items[i].ID]; ok {
			items[i].DoneWith = &with
		}
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (a *API) MaintenanceCalendar(c *gin.Context) {
	schedules, err := a.Store.ListPMSchedules(c.Request.Context(), c.Query("asset"))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	workOrders, err := a.Store.ListWorkOrders(c.Request.Context(), "open", 100)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"pm_schedules": schedules, "open_work_orders": workOrders})
}
