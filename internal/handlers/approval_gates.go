package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainhttp"
	"github.com/gin-gonic/gin"

	"iag-mes/backend/internal/approvals"
	appmw "iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/store"
)

// With APPROVAL_CHAINS_FROM_DB on, MES's two approvals of someone else's work
// run on stored chains:
//
//   - the go-ahead for a work order over its factory's threshold (approve /
//     reject);
//   - the supervisor's check of finished work (signoff/supervisor).
//
// Each still writes the stamp it always wrote, but only when its chain has
// finished: with one desk (the seeded default) that is at once; with more, the
// stamp waits for the last desk. What stays code: whether a work order needs
// approval at all (the factory's threshold, ApplyApprovalRule), the rules about
// the record (four eyes, a reason for a refusal, the technician cannot check
// their own work), and the technician's sign-off, which records who did the
// work rather than approving it.

// gateGuard is the route check for an approval verb. Off, it is the permission
// check the verb always had. On, any signed-in caller reaches the handler and
// the chain decides: a desk added for a group that does not hold the MES
// permission would otherwise never get past the route.
func gateGuard(g *approvals.Gates, perm string) gin.HandlerFunc {
	if g == nil {
		return appmw.RequirePermission(perm)
	}
	return func(c *gin.Context) { c.Next() }
}

// MountApprovalChains serves the shared admin API (list, history, draft,
// confirm, discard, reload) and the read API for the iag-admin "Approval chains"
// screen and the apps. A no-op when stored chains are off.
func (a *API) MountApprovalChains(v1 *gin.RouterGroup) {
	if a.Chains == nil {
		return
	}
	h := &chainhttp.Handlers{
		Store:   a.Chains.Store,
		ActorID: appmw.ActorName,
		MayConfirmMoney: func(c *gin.Context) bool {
			return appmw.HasPermission(c, "finance.confirm_money_approval_chains")
		},
	}
	h.MountRead(v1)
	h.MountAdmin(v1.Group("", appmw.RequirePermission("mes.manage_approval_chains")))
	// Where a work order stands on a gate: who it waits on, and who has signed.
	v1.GET("/approval-progress/:gate/:num", appmw.RequirePermission("mes.view_work_order"), func(c *gin.Context) {
		gate := c.Param("gate")
		if gate != approvals.ChainApproval && gate != approvals.ChainSupervisor {
			c.JSON(http.StatusNotFound, gin.H{"error": "unknown approval gate"})
			return
		}
		p, ok, err := a.Chains.Progress(c.Request.Context(), approvals.Entity, c.Param("num"), gate)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "no approval has started on this work order"})
			return
		}
		c.JSON(http.StatusOK, p)
	})
}

// approvalActor is the signed-in caller as the engine sees them: their groups,
// a role for each approval permission they hold (which is what the seeded desks
// are held by), and an admin override for a superuser.
func approvalActor(c *gin.Context) approvalchain.Actor {
	act := approvalchain.Actor{ID: appmw.ActorName(c)}
	if claims, ok := appmw.PlatformClaims(c); ok && claims != nil {
		act.Groups = append(act.Groups, claims.Groups...)
		act.Admin = claims.IsSuperuser
	}
	if appmw.HasPermission(c, "mes.approve_work_order") {
		act.Roles = append(act.Roles, approvals.PermissionRole("mes.approve_work_order"))
	}
	act.HasPerm = func(code string) bool { return appmw.HasPermission(c, code) }
	return act
}

// writeGateError answers an engine error, or says it was not one.
func writeGateError(c *gin.Context, chain string, err error) bool {
	status, ok := approvals.HTTPStatus(err)
	if !ok {
		return false
	}
	body := gin.H{"error": err.Error(), "gate": chain}
	if errors.Is(err, approvalchain.ErrForbidden) || errors.Is(err, approvalchain.ErrMissingPermission) {
		body = gin.H{"error": "permission denied: mes.approve_work_order",
			"required_permission": "mes.approve_work_order", "gate": chain}
	}
	c.JSON(status, body)
	return true
}

func pendingBody(chain string, out approvals.Outcome) gin.H {
	return gin.H{"status": "awaiting_next_desk", "gate": chain, "progress": out.Progress}
}

func costMeasures(wo *store.WorkOrder) (float64, map[string]float64) {
	est := store.EstimatedCost(wo)
	return est, map[string]float64{approvals.MeasureEstimatedCost: est}
}

// startApprovalWalk pins a new walk to the chain version in force when a work
// order is raised over its threshold, so it keeps those desks if the chain is
// changed before anyone decides. A failure is logged, not fatal: the first
// decision opens the walk on whatever is active then.
func (a *API) startApprovalWalk(ctx context.Context, wo *store.WorkOrder, requester string) {
	if a.Chains == nil {
		return
	}
	est, m := costMeasures(wo)
	if err := a.Chains.Start(ctx, approvals.Entity, wo.Num, approvals.ChainApproval, requester, est, m); err != nil {
		slog.Warn("approval walk not pinned at raise", "work_order", wo.Num, "err", err)
	}
}

// decideApprovalOnChain is approve / reject on a stored chain.
func (a *API) decideApprovalOnChain(c *gin.Context, approve bool, reason string) {
	ctx := c.Request.Context()
	num := c.Param("num")
	actor := appmw.ActorName(c)
	wo, err := a.Store.GetWorkOrder(ctx, num)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	// The rules about the record run first, whoever holds the desk.
	if err := store.CheckApprovalDecision(wo, approve, reason, actor); err != nil {
		writeStoreError(c, err)
		return
	}
	var item *store.WorkOrder
	est, measures := costMeasures(wo)
	out, err := a.Chains.Decide(ctx, approvals.DecideInput{
		Entity: approvals.Entity, ID: num, Chain: approvals.ChainApproval,
		Requester: store.ApprovalRequester(wo), Amount: est, Measures: measures,
		Approve: approve, Reason: reason, Actor: approvalActor(c),
	}, func(ctx context.Context) error {
		var err error
		item, err = a.Store.ApplyApprovalDecision(ctx, wo, approve, reason, actor)
		return err
	})
	if err != nil {
		if !writeGateError(c, approvals.ChainApproval, err) {
			writeStoreError(c, err)
		}
		return
	}
	if !out.Decided {
		c.JSON(http.StatusAccepted, pendingBody(approvals.ChainApproval, out))
		return
	}
	c.JSON(http.StatusOK, item)
}

// supervisorSignoffOnChain is the supervisor's check on a stored chain: the
// sign-off is written when the last desk has signed.
func (a *API) supervisorSignoffOnChain(c *gin.Context, sig store.PaperSignature) {
	ctx := c.Request.Context()
	num := c.Param("num")
	var out approvals.Outcome
	gate := func(wo *store.WorkOrder, technician string, write func(context.Context) error) (bool, error) {
		est, measures := costMeasures(wo)
		var err error
		out, err = a.Chains.Decide(ctx, approvals.DecideInput{
			Entity: approvals.Entity, ID: num, Chain: approvals.ChainSupervisor,
			Requester: technician, Amount: est, Measures: measures,
			Approve: true, Actor: approvalActor(c),
		}, write)
		return out.Decided, err
	}
	item, pending, err := a.Store.SignoffVia(ctx, num, "supervisor", appmw.ActorName(c), gate, sig)
	if err != nil {
		if !writeGateError(c, approvals.ChainSupervisor, err) {
			writeStoreError(c, err)
		}
		return
	}
	if pending {
		c.JSON(http.StatusAccepted, pendingBody(approvals.ChainSupervisor, out))
		return
	}
	c.JSON(http.StatusOK, item)
}
