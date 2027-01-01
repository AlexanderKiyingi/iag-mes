package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-mes/backend/internal/clients"
	"iag-mes/backend/internal/config"
	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/events"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/outbox"
	"iag-mes/backend/internal/store"
)

func TestFinanceClaims(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	sfx := uuid.NewString()[:6]
	if _, err := st.CreatePlant(ctx, store.Plant{Code: "fc-" + sfx, Name: "Coffee Park"}); err != nil {
		t.Fatal(err)
	}
	sec, err := st.CreateSection(ctx, "fc-"+sfx, store.Section{Code: "r1", Name: "Roastery 1", LineType: "roasting"})
	if err != nil {
		t.Fatal(err)
	}
	roaster, cooler := "R1-RST-"+sfx, "R1-CLR-"+sfx
	for _, tag := range []string{roaster, cooler} {
		if _, err := st.CreateAsset(ctx, sec.ID, store.Asset{Tag: tag, Name: "M " + tag, Category: "Other", Criticality: "C"}); err != nil {
			t.Fatal(err)
		}
	}
	a, b := "ME-A-"+sfx, "ME-B-"+sfx
	fin := &fakeFinance{assets: []clients.FixedAsset{
		{AssetRef: a, Description: "ROASTER", Status: "active"},
		{AssetRef: b, Description: "COOLER", Status: "active"},
		// Finance used the machine's own code.
		{AssetRef: cooler, Description: "COOLER 1", Status: "active"},
	}}
	api := &API{Store: st, Cfg: &config.Config{}, Finance: fin}
	call := func(h func(*API, *gin.Context), body, key, value string, want int, says string) string {
		t.Helper()
		w := callClaim(t, api, h, http.MethodPost, body, gin.Params{{Key: key, Value: value}})
		if w.Code != want && !(want == 204 && w.Code == 200) || !strings.Contains(w.Body.String(), says) {
			t.Fatalf("got %d %s, want %d %q", w.Code, w.Body.String(), want, says)
		}
		return w.Body.String()
	}
	suggest := func(tag, ref string, want int, says string) string {
		t.Helper()
		return call((*API).SuggestFinanceAsset, `{"asset_ref":"`+ref+`"}`, "tag", tag, want, says)
	}
	// waiting is the id of the suggestion Finance sees for a machine.
	waiting := func(tag string) string {
		t.Helper()
		var out struct{ Items []store.UnlinkedMachine }
		if err := json.Unmarshal([]byte(call((*API).FinanceClaims, "", "", "", 200, tag)), &out); err != nil {
			t.Fatal(err)
		}
		for _, m := range out.Items {
			if m.Tag == tag && m.Claim != nil {
				if m.Factory != "Coffee Park" || m.Floor != "Roastery 1" {
					t.Fatalf("where it stands: %+v", m)
				}
				return m.ID.String()
			}
		}
		return ""
	}
	options := func(tag string) string {
		w := callClaimAt(t, api, (*API).FinanceAssetOptions, "/x?for="+tag)
		return w
	}

	suggest(roaster, "", 400, "Pick the asset")
	suggest(roaster, "NOPE", 400, "no asset NOPE")
	suggest("GHOST-"+sfx, a, 404, "")
	// An asset with another machine's code is that machine.
	suggest(roaster, cooler, 409, "already machine "+cooler)
	if o := options(cooler); !strings.Contains(o, cooler) {
		t.Fatalf("a machine is not offered the asset with its own code: %s", o)
	}
	if o := options(roaster); strings.Contains(o, cooler) || !strings.Contains(o, a) {
		t.Fatalf("options for the roaster: %s", o)
	}

	if got := suggest(roaster, a, 201, `"finance_claim"`); strings.Contains(got, `"finance_asset_ref"`) {
		t.Fatalf("linked before Finance confirmed: %s", got)
	}
	suggest(cooler, a, 409, "already suggested")
	if o := options(cooler); strings.Contains(o, a) {
		t.Fatalf("offered an asset waiting for another machine: %s", o)
	}

	// Refused, with the reason on the machine; then suggested again.
	first := waiting(roaster)
	call((*API).RefuseFinanceClaim, `{"reason":" "}`, "id", first, 400, "say why")
	call((*API).RefuseFinanceClaim, `{"reason":"That is the building"}`, "id", first, 204, "")
	if m, _ := st.GetAssetByTag(ctx, roaster); m.FinanceClaim == nil || m.FinanceClaim.Status != "refused" || m.FinanceClaim.Reason != "That is the building" {
		t.Fatalf("refused: %+v", m.FinanceClaim)
	}
	call((*API).ConfirmFinanceClaim, "", "id", first, 409, "already refused")
	if waiting(roaster) != "" {
		t.Fatal("a refused suggestion is still waiting")
	}

	// Taken back, and changed.
	suggest(roaster, a, 201, "")
	call((*API).WithdrawFinanceAsset, "", "tag", roaster, 204, "")
	call((*API).WithdrawFinanceAsset, "", "tag", roaster, 404, "")
	if m, _ := st.GetAssetByTag(ctx, roaster); m.FinanceClaim != nil {
		t.Fatalf("withdrawn still shown: %+v", m.FinanceClaim)
	}
	suggest(roaster, b, 201, "")
	suggest(roaster, a, 201, "")

	// Disposed of since it was suggested.
	id := waiting(roaster)
	fin.assets[0].Status = "disposed"
	call((*API).ConfirmFinanceClaim, "", "id", id, 400, "disposed")
	fin.assets[0].Status = "active"
	call((*API).ConfirmFinanceClaim, "", "id", id, 200, a)
	m, err := st.GetAssetByTag(ctx, roaster)
	if err != nil || m.Tag != roaster || m.FinanceAssetRef == nil || *m.FinanceAssetRef != a || m.FinanceClaim != nil {
		t.Fatalf("confirmed: %+v %v", m, err)
	}
	call((*API).ConfirmFinanceClaim, "", "id", id, 409, "")
	suggest(roaster, b, 409, "already linked")
	suggest(cooler, a, 409, "already machine "+roaster)

	// Finance's code and the machine's are the same.
	suggest(cooler, cooler, 201, "")
	call((*API).ConfirmFinanceClaim, "", "id", waiting(cooler), 200, cooler)
	call((*API).ConfirmFinanceClaim, "", "id", "not-an-id", 404, "")
	call((*API).ConfirmFinanceClaim, "", "id", uuid.NewString(), 404, "")

	// Type and criticality can be put right after registration.
	patch := func(body string, want int, says string) {
		t.Helper()
		call((*API).PatchAsset, body, "tag", roaster, want, says)
	}
	patch(`{"category":"Roaster","criticality":"A"}`, 200, `"criticality":"A"`)
	patch(`{"name":"Roaster 240"}`, 200, `"category":"Roaster","criticality":"A"`)
	patch(`{"criticality":"Z"}`, 400, "criticality")
}

func TestARetiredMachineIsNotClaimed(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	sfx := uuid.NewString()[:6]
	if _, err := st.CreatePlant(ctx, store.Plant{Code: "fr-" + sfx, Name: "F"}); err != nil {
		t.Fatal(err)
	}
	sec, err := st.CreateSection(ctx, "fr-"+sfx, store.Section{Code: "r", Name: "R", LineType: "general"})
	if err != nil {
		t.Fatal(err)
	}
	tag := "RT-" + sfx
	if _, err := st.CreateAsset(ctx, sec.ID, store.Asset{Tag: tag, Name: "Old", Category: "Other"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SuggestFinanceAsset(ctx, tag, "ME-"+sfx, "OLD", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mes_assets SET status = 'retired' WHERE tag = $1`, tag); err != nil {
		t.Fatal(err)
	}
	if err := st.SuggestFinanceAsset(ctx, tag, "ME-"+sfx, "OLD", "x"); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("suggest: %v", err)
	}
	list, err := st.UnlinkedMachines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		if m.Tag == tag {
			t.Fatal("a retired machine is offered to Finance")
		}
	}
}

// An asset still under construction in Finance becomes ready when its machine
// is commissioned. Claimed after that, Finance has to be told then.
func TestFinanceHearsOfAMachineCommissionedBeforeItsClaim(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	bus := events.New(events.Config{Enabled: true, Brokers: []string{"127.0.0.1:1"}})
	bus.SetOutbox(outbox.NewStore(pool))
	st := store.New(pool)
	st.SetEventBus(bus)
	sfx := uuid.NewString()[:6]
	if _, err := st.CreatePlant(ctx, store.Plant{Code: "fh-" + sfx, Name: "F"}); err != nil {
		t.Fatal(err)
	}
	sec, err := st.CreateSection(ctx, "fh-"+sfx, store.Section{Code: "r", Name: "R", LineType: "general"})
	if err != nil {
		t.Fatal(err)
	}
	for tag, attrs := range map[string]map[string]any{
		"CM-" + sfx: {"commissionedOn": "2026-12-30", "commissioningWO": "WO-9", "manufacturer": "Probat", "serialNumber": "S1"},
		"NC-" + sfx: nil,
	} {
		if _, err := st.CreateAsset(ctx, sec.ID, store.Asset{Tag: tag, Name: "M", Category: "Other", Attrs: attrs}); err != nil {
			t.Fatal(err)
		}
		if err := st.SuggestFinanceAsset(ctx, tag, "ME-"+tag, "M", "x"); err != nil {
			t.Fatal(err)
		}
	}
	list, err := st.UnlinkedMachines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		if strings.HasSuffix(m.Tag, sfx) {
			if _, err := st.ConfirmFinanceClaim(ctx, *m.ID, "Finance"); err != nil {
				t.Fatal(err)
			}
		}
	}
	var got string
	if err := pool.QueryRow(ctx, `
		SELECT string_agg(concat_ws('|', payload#>>'{data,asset_tag}', payload#>>'{data,finance_asset_ref}', payload#>>'{data,commissioned_on}', payload#>>'{data,work_order_num}'), ',')
		FROM mes_event_outbox WHERE event_type = $1 AND event_key LIKE '%' || $2`, events.TypeAssetCommissioned, sfx).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "CM-" + sfx + "|ME-CM-" + sfx + "|2026-12-30|WO-9"; got != want {
		t.Fatalf("told Finance %q, want %q", got, want)
	}

	// Stores hears of both, and of neither before the claim.
	rows, err := pool.Query(ctx, `
		SELECT concat_ws('|', event_type, payload#>>'{data,tag}', payload#>>'{data,finance_asset_ref}', payload#>>'{data,maker}', payload#>>'{data,serial_no}', payload#>>'{data,place}')
		FROM mes_event_outbox WHERE event_type IN ($1, $2) AND event_key LIKE '%' || $3 ORDER BY event_type, event_key`, events.TypeAssetCreated, events.TypeAssetUpdated, sfx)
	if err != nil {
		t.Fatal(err)
	}
	said, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{
		"mes.asset.created|CM-" + sfx, "mes.asset.created|NC-" + sfx,
		"mes.asset.updated|CM-" + sfx + "|ME-CM-" + sfx + "|Probat|S1|R, F",
		"mes.asset.updated|NC-" + sfx + "|ME-NC-" + sfx + "|R, F",
	}; !slices.Equal(said, want) {
		t.Fatalf("told Stores %q, want %q", said, want)
	}
}

func TestOnlyFinanceAnswersAClaim(t *testing.T) {
	want := map[string]bool{
		"POST /api/v1/assets/:tag/finance-claim": false, "DELETE /api/v1/assets/:tag/finance-claim": false,
		"GET /api/v1/finance-claims": false, "POST /api/v1/finance-claims/:id/confirm": false, "POST /api/v1/finance-claims/:id/refuse": false,
	}
	r := NewRouter(RouterDeps{API: &API{Cfg: &config.Config{ServiceName: "mes-test"}}})
	for _, route := range r.Routes() {
		delete(want, route.Method+" "+route.Path)
	}
	if len(want) > 0 {
		t.Fatalf("no route: %v", want)
	}
	// Nobody signed in, lenient RBAC: the Finance routes still refuse. The
	// store is nil, so one that let the call through would panic.
	for _, p := range []string{"GET /api/v1/finance-claims", "POST /api/v1/finance-claims/x/confirm", "POST /api/v1/finance-claims/x/refuse"} {
		method, path, _ := strings.Cut(p, " ")
		if code := serve(r, method, path); code != http.StatusForbidden {
			t.Errorf("%s: %d", p, code)
		}
	}
}

func serve(h http.Handler, method, path string) int {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w.Code
}

func callClaimAt(t *testing.T, api *API, h func(*API, *gin.Context), target string) string {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, target, nil)
	h(api, c)
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", target, w.Code, w.Body.String())
	}
	return w.Body.String()
}
