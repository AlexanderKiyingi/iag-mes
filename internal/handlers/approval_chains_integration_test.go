package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/alvor-technologies/iag-platform-go/authclient"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-mes/backend/internal/approvals"
	"iag-mes/backend/internal/config"
	"iag-mes/backend/internal/ctxkeys"
	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/store"
)

// Tests for APPROVAL_CHAINS_FROM_DB: work-order approval and the supervisor's
// check on stored chains. Need TEST_DATABASE_URL.

type mesRig struct {
	t      *testing.T
	st     *store.Store
	gates  *approvals.Gates
	engine *gin.Engine
	who    struct {
		name   string
		groups []string
		perms  []string
	}
	tag string
}

func newMESRig(t *testing.T) *mesRig {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// A clean slate for this service's chains: tests change them.
	for _, q := range []string{
		`DELETE FROM approval_chains WHERE service = 'mes'`,
		`DELETE FROM approval_chain_changes WHERE service = 'mes'`,
		`DELETE FROM mes_approval_states`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("reset: %v", err)
		}
	}
	g, err := approvals.New(ctx, pool)
	if err != nil {
		t.Fatalf("approvals.New: %v", err)
	}
	st := store.New(pool)
	rig := &mesRig{t: t, st: st, gates: g}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(ctxkeys.Claims, &authclient.Claims{
			PrincipalType: authclient.PrincipalUser, Name: rig.who.name,
			Groups: rig.who.groups, Permissions: rig.who.perms,
		})
		c.Set(ctxkeys.Permissions, rig.who.perms)
		c.Set(ctxkeys.UserID, uuid.New())
		c.Next()
	})
	api := &API{Cfg: &config.Config{ServiceName: "test"}, Store: st, Chains: g, Pool: pool}
	v1 := r.Group("/api/v1")
	v1.POST("/work-orders", api.CreateWorkOrder)
	v1.POST("/work-orders/:num/start", api.StartWorkOrder)
	v1.POST("/work-orders/:num/signoff/supervisor", gateGuard(api.Chains, "mes.approve_work_order"), api.signoff("supervisor"))
	v1.POST("/work-orders/:num/approve", gateGuard(api.Chains, "mes.approve_work_order"), api.decideApproval(true))
	v1.POST("/work-orders/:num/reject", gateGuard(api.Chains, "mes.approve_work_order"), api.decideApproval(false))
	api.MountApprovalChains(v1)
	rig.engine = r

	// A factory with a 500,000 threshold and a machine on it.
	sfx := uuid.NewString()[:6]
	plant := "ch-" + sfx
	if _, err := st.CreatePlant(ctx, store.Plant{Code: plant, Name: plant}); err != nil {
		t.Fatalf("plant: %v", err)
	}
	threshold := 500000.0
	if _, err := st.UpdatePlant(ctx, plant, store.PlantPatch{ApprovalThreshold: &threshold}); err != nil {
		t.Fatalf("threshold: %v", err)
	}
	sec, err := st.CreateSection(ctx, plant, store.Section{Code: "hull", Name: "Hulling", LineType: "general"})
	if err != nil {
		t.Fatalf("section: %v", err)
	}
	rig.tag = "H-" + sfx
	if _, err := st.CreateAsset(ctx, sec.ID, store.Asset{Tag: rig.tag, Name: "Huller", Category: "huller", Status: "running"}); err != nil {
		t.Fatalf("asset: %v", err)
	}
	return rig
}

func (r *mesRig) as(name string, groups []string, perms ...string) {
	r.who.name, r.who.groups, r.who.perms = name, groups, perms
}

func (r *mesRig) do(method, path string, body any) (int, string) {
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	r.engine.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// raise creates a work order with an estimate and returns its number.
func (r *mesRig) raise(cost float64) string {
	r.t.Helper()
	code, body := r.do(http.MethodPost, "/api/v1/work-orders", map[string]any{
		"title": "Rebuild gearbox", "asset_tag": r.tag, "wo_type": "overhaul",
		"priority": "medium", "status": "open", "attrs": map[string]any{"estimatedCost": cost},
	})
	if code != http.StatusCreated {
		r.t.Fatalf("raise: %d %s", code, body)
	}
	var wo store.WorkOrder
	_ = json.Unmarshal([]byte(body), &wo)
	return wo.Num
}

func (r *mesRig) draftAndConfirm(chain string, def map[string]any) {
	r.t.Helper()
	r.as("admin", nil, "mes.manage_approval_chains")
	if code, body := r.do(http.MethodPut, "/api/v1/admin/approval-chains/"+chain, def); code != http.StatusOK {
		r.t.Fatalf("draft %s: %d %s", chain, code, body)
	}
	// Neither MES chain moves money: the person who drafted may confirm.
	if code, body := r.do(http.MethodPost, "/api/v1/admin/approval-chains/"+chain+"/confirm", map[string]any{}); code != http.StatusOK {
		r.t.Fatalf("confirm %s: %d %s", chain, code, body)
	}
}

func approverDesk() map[string]any {
	return map[string]any{"key": "approve", "label": "Approver",
		"rolePatterns": []string{"^permission:mes\\.approve_work_order$"}, "requiredPerm": "mes.approve_work_order", "actionLabel": "Approve"}
}

func TestIntegration_MESApprovalChainsSeedMatchesToday(t *testing.T) {
	rig := newMESRig(t)
	defs, err := rig.gates.Store.Active(context.Background())
	if err != nil || len(defs) != 2 {
		t.Fatalf("chains: %v %+v", err, defs)
	}
	for _, d := range defs {
		if d.Version != 1 || d.MovesMoney || len(d.Desks) != 1 || d.Desks[0].MinValue != 0 ||
			d.Desks[0].RequiredPerm != "mes.approve_work_order" || len(d.Desks[0].Groups) != 0 || d.Desks[0].Skippable {
			t.Errorf("%s does not match today's rule: %+v", d.Key, d)
		}
		switch d.Key {
		case approvals.ChainApproval:
			if d.Desks[0].AllowRequester {
				t.Error("approval desk must refuse the person who raised the work order")
			}
		case approvals.ChainSupervisor:
			if !d.Desks[0].AllowRequester {
				t.Error("supervisor desk leaves the technician rule to the store")
			}
		default:
			t.Errorf("unexpected chain %s", d.Key)
		}
	}
}

// With the seeded one-desk chains, approve / reject behave as before.
func TestIntegration_MESApprovalOneDeskBehavesAsBefore(t *testing.T) {
	rig := newMESRig(t)
	ctx := context.Background()

	rig.as("Planner D", nil, "mes.add_work_order")
	small := rig.raise(100000)
	if wo, _ := rig.st.GetWorkOrder(ctx, small); wo.Attrs["approval"] != nil {
		t.Errorf("under the threshold should not wait: %+v", wo.Attrs)
	}
	num := rig.raise(750000)
	if key, ok, _ := rig.gates.Pinned(ctx, approvals.Entity, num, approvals.ChainApproval); !ok || key != "work_order.approval@1" {
		t.Errorf("walk pinned at raise: %q %v", key, ok)
	}
	if code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/start", nil); code != http.StatusConflict {
		t.Fatalf("start while pending: %d %s", code, body)
	}
	// Four eyes, as the store said before: 409.
	rig.as("planner d", nil, "mes.approve_work_order")
	if code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/approve", nil); code != http.StatusConflict ||
		!strings.Contains(body, "cannot approve it") {
		t.Fatalf("self-approval: %d %s", code, body)
	}
	// Without the permission: 403 naming it.
	rig.as("Clerk", nil, "mes.view_work_order")
	if code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/approve", nil); code != http.StatusForbidden ||
		!strings.Contains(body, "mes.approve_work_order") {
		t.Fatalf("no permission: %d %s", code, body)
	}
	// A refusal needs a reason.
	rig.as("Manager E", nil, "mes.approve_work_order")
	if code, _ := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/reject", map[string]any{}); code != http.StatusBadRequest {
		t.Errorf("refusal without a reason: %d, want 400", code)
	}
	if code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/approve", nil); code != http.StatusOK {
		t.Fatalf("approve: %d %s", code, body)
	}
	if code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/start", nil); code != http.StatusOK {
		t.Fatalf("start after approval: %d %s", code, body)
	}
	if code, _ := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/approve", nil); code != http.StatusConflict {
		t.Errorf("approving twice: %d, want 409", code)
	}

	// A refusal cancels the work order.
	rig.as("Planner D", nil, "mes.add_work_order")
	n2 := rig.raise(900000)
	rig.as("Manager E", nil, "mes.approve_work_order")
	if code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+n2+"/reject", map[string]any{"reason": "do it at the next shutdown"}); code != http.StatusOK {
		t.Fatalf("reject: %d %s", code, body)
	}
	if wo, _ := rig.st.GetWorkOrder(ctx, n2); wo.Status != "cancelled" {
		t.Errorf("status after refusal = %q", wo.Status)
	}
}

// A second desk makes the stamp wait; a work order keeps the version it was
// raised on; a desk can engage on the estimate.
func TestIntegration_MESApprovalPinningAndMeasure(t *testing.T) {
	rig := newMESRig(t)
	ctx := context.Background()

	rig.draftAndConfirm(approvals.ChainApproval, map[string]any{
		"label": "Work order approval", "terminalLabel": "Approved", "note": "plant manager above 1m",
		"desks": []map[string]any{
			approverDesk(),
			{"key": "plant_manager", "label": "Plant manager", "groups": []string{"mes-plant-managers"},
				"measure": approvals.MeasureEstimatedCost, "minValue": 1000000},
		},
	})

	rig.as("Planner D", nil, "mes.add_work_order")
	mid := rig.raise(750000)   // below the plant manager's band
	high := rig.raise(1200000) // above it
	for _, n := range []string{mid, high} {
		if key, _, _ := rig.gates.Pinned(ctx, approvals.Entity, n, approvals.ChainApproval); key != "work_order.approval@2" {
			t.Fatalf("%s pinned %q, want @2", n, key)
		}
	}

	rig.as("Manager E", nil, "mes.approve_work_order")
	if code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+mid+"/approve", nil); code != http.StatusOK {
		t.Fatalf("mid: %d %s", code, body)
	}
	code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+high+"/approve", nil)
	if code != http.StatusAccepted || !strings.Contains(body, "awaiting_next_desk") {
		t.Fatalf("high, first desk: %d %s, want 202", code, body)
	}
	if wo, _ := rig.st.GetWorkOrder(ctx, high); wo.Attrs["approval"].(map[string]any)["state"] != "pending" {
		t.Fatalf("stamped before the last desk: %+v", wo.Attrs["approval"])
	}
	// Manager E holds no seat on the second desk.
	if code, _ := rig.do(http.MethodPost, "/api/v1/work-orders/"+high+"/approve", nil); code != http.StatusForbidden {
		t.Errorf("second desk by a non-member: %d, want 403", code)
	}

	// Change the chain while it is half approved: back to one desk.
	rig.draftAndConfirm(approvals.ChainApproval, map[string]any{
		"label": "Work order approval", "terminalLabel": "Approved", "note": "no plant manager",
		"desks": []map[string]any{approverDesk()},
	})
	// It keeps its own two desks: a plant manager, who holds no MES permission, finishes it.
	rig.as("Plant Manager", []string{"mes-plant-managers"})
	if code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+high+"/approve", nil); code != http.StatusOK {
		t.Fatalf("plant manager desk: %d %s", code, body)
	}
	if wo, _ := rig.st.GetWorkOrder(ctx, high); wo.Attrs["approval"].(map[string]any)["state"] != "approved" {
		t.Errorf("after the last desk: %+v", wo.Attrs["approval"])
	}
	if key, _, _ := rig.gates.Pinned(ctx, approvals.Entity, high, approvals.ChainApproval); key != "work_order.approval@2" {
		t.Errorf("version changed under a work order: %q", key)
	}
	// A new work order takes the new version.
	rig.as("Planner D", nil, "mes.add_work_order")
	next := rig.raise(1500000)
	if key, _, _ := rig.gates.Pinned(ctx, approvals.Entity, next, approvals.ChainApproval); key != "work_order.approval@3" {
		t.Errorf("new work order pinned %q, want @3", key)
	}
}

// The supervisor's check: seeded it signs at once; with a second desk the
// sign-off waits; the technician still cannot check their own work.
func TestIntegration_MESSupervisorCheckOnChain(t *testing.T) {
	rig := newMESRig(t)
	ctx := context.Background()
	num, _ := rig.st.NextWorkOrderNum(ctx)
	if _, err := rig.st.CreateWorkOrder(ctx, store.WorkOrder{Num: num, Title: "Monthly PM", AssetTag: rig.tag, WOType: "preventive"}); err != nil {
		t.Fatal(err)
	}
	// Before completion the check refuses, as before.
	rig.as("Supervisor B", nil, "mes.approve_work_order")
	if code, _ := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/signoff/supervisor", nil); code != http.StatusConflict {
		t.Fatalf("check before completion: %d, want 409", code)
	}
	if _, err := rig.st.Signoff(ctx, num, "technician", "Tech C"); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.CompleteWorkOrder(ctx, num); err != nil {
		t.Fatal(err)
	}
	// The technician cannot check their own work, even holding the permission.
	rig.as("tech c", nil, "mes.approve_work_order")
	if code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/signoff/supervisor", nil); code != http.StatusConflict ||
		!strings.Contains(body, "technician who did the work") {
		t.Fatalf("technician checking own work: %d %s", code, body)
	}
	rig.as("Clerk", nil, "mes.view_work_order")
	if code, _ := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/signoff/supervisor", nil); code != http.StatusForbidden {
		t.Fatalf("no permission: %d, want 403", code)
	}

	// Add a QA desk, then sign.
	rig.draftAndConfirm(approvals.ChainSupervisor, map[string]any{
		"label": "Supervisor check", "terminalLabel": "Checked", "note": "QA co-signs",
		"desks": []map[string]any{
			{"key": "supervisor", "label": "Supervisor", "rolePatterns": []string{"^permission:mes\\.approve_work_order$"},
				"requiredPerm": "mes.approve_work_order", "allowRequester": true, "actionLabel": "Sign off"},
			{"key": "qa", "label": "Quality", "groups": []string{"mes-qa"}},
		},
	})
	rig.as("Supervisor B", nil, "mes.approve_work_order")
	code, body := rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/signoff/supervisor", nil)
	if code != http.StatusAccepted {
		t.Fatalf("first desk: %d %s, want 202", code, body)
	}
	if wo, _ := rig.st.GetWorkOrder(ctx, num); wo.Attrs["signoff"].(map[string]any)["supervisor"] != nil {
		t.Fatalf("supervisor sign-off written before QA: %+v", wo.Attrs["signoff"])
	}
	rig.as("Quality Lead", []string{"mes-qa"})
	if code, body = rig.do(http.MethodPost, "/api/v1/work-orders/"+num+"/signoff/supervisor", nil); code != http.StatusOK {
		t.Fatalf("QA desk: %d %s", code, body)
	}
	wo, _ := rig.st.GetWorkOrder(ctx, num)
	sup, _ := wo.Attrs["signoff"].(map[string]any)["supervisor"].(map[string]any)
	if sup == nil || sup["by"] != "Quality Lead" {
		t.Errorf("sign-off after the last desk: %+v", wo.Attrs["signoff"])
	}
	if key, _, _ := rig.gates.Pinned(ctx, approvals.Entity, num, approvals.ChainSupervisor); key != "work_order.supervisor_check@2" {
		t.Errorf("pinned %q", key)
	}
}

// The shared routes mount beside MES's own without a clash, only with the
// switch on, and the admin ones need mes.manage_approval_chains.
func TestApprovalChainRoutesMountOnlyWhenOn(t *testing.T) {
	has := func(api *API) map[string]bool {
		out := map[string]bool{}
		for _, rt := range NewRouter(RouterDeps{API: api}).Routes() {
			out[rt.Method+" "+rt.Path] = true
		}
		return out
	}
	off := has(&API{Cfg: &config.Config{ServiceName: "test"}})
	if off["GET /api/v1/admin/approval-chains"] || off["GET /api/v1/approval-chains"] {
		t.Error("chain routes mounted with the switch off")
	}
	// With the switch on, a Gates value is enough to mount (no database here).
	on := has(&API{Cfg: &config.Config{ServiceName: "test"}, Chains: &approvals.Gates{Store: nil}})
	for _, want := range []string{
		"GET /api/v1/approval-chains", "GET /api/v1/approval-chains/:chain",
		"GET /api/v1/admin/approval-chains", "PUT /api/v1/admin/approval-chains/:chain",
		"POST /api/v1/admin/approval-chains/:chain/confirm", "DELETE /api/v1/admin/approval-chains/:chain/draft",
		"GET /api/v1/admin/approval-chains/:chain/history", "POST /api/v1/admin/approval-chains/reload",
		"GET /api/v1/approval-progress/:gate/:num",
		"POST /api/v1/work-orders/:num/approve", "POST /api/v1/work-orders/:num/signoff/supervisor",
	} {
		if !on[want] {
			t.Errorf("route missing: %s", want)
		}
	}
}
