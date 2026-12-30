package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"iag-mes/backend/internal/clients"
	"iag-mes/backend/internal/config"
	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/store"
)

type fakeFinance struct {
	assets []clients.FixedAsset
	err    error
}

func (f fakeFinance) ListFixedAssets(context.Context) ([]clients.FixedAsset, error) {
	return f.assets, f.err
}

func (f fakeFinance) GetFixedAsset(_ context.Context, ref string) (*clients.FixedAsset, error) {
	for i := range f.assets {
		if f.assets[i].AssetRef == ref {
			return &f.assets[i], f.err
		}
	}
	return nil, f.err
}

// Store is nil: a machine that reached it would panic, so nothing was saved.
func TestAMachineFinanceDoesNotVouchForIsNotSaved(t *testing.T) {
	need := &config.Config{MachinesRequireFinanceAsset: true}
	sec := uuid.NewString()
	fin := fakeFinance{assets: []clients.FixedAsset{{AssetRef: "ME1", Status: "disposed"}, {AssetRef: "ME2", Status: "written_off"}}}
	for name, tc := range map[string]struct {
		api  *API
		ref  string
		code int
		says string
	}{
		"typed in":      {&API{Cfg: need, Finance: fin}, "", 400, "asset list"},
		"blank":         {&API{Cfg: need, Finance: fin}, "  ", 400, "asset list"},
		"unknown":       {&API{Cfg: need, Finance: fin}, "NOPE", 400, "no asset NOPE"},
		"disposed":      {&API{Cfg: need, Finance: fin}, "ME1", 400, "disposed"},
		"written off":   {&API{Cfg: need, Finance: fin}, "ME2", 400, "written off"},
		"finance down":  {&API{Cfg: need, Finance: fakeFinance{err: errors.New("dial")}}, "ME1", 502, "not saved"},
		"not connected": {&API{Cfg: &config.Config{}}, "ME1", 503, "UPSTREAM_FINANCE"},
	} {
		body := `{"section_id":"` + sec + `","tag":"T-1","name":"X","category":"other","finance_asset_ref":"` + tc.ref + `"}`
		w := callClaim(t, tc.api, (*API).CreateAsset, http.MethodPost, body, nil)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.says) {
			t.Errorf("%s: got %d %s", name, w.Code, w.Body.String())
		}
	}
}

func TestAMachineIsRegisteredFromItsAsset(t *testing.T) {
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
	if _, err := st.CreatePlant(ctx, store.Plant{Code: "fa-" + sfx, Name: "F"}); err != nil {
		t.Fatal(err)
	}
	sec, err := st.CreateSection(ctx, "fa-"+sfx, store.Section{Code: "r", Name: "R", LineType: "general"})
	if err != nil {
		t.Fatal(err)
	}
	a, b := "ME-A-"+sfx, "ME B/"+sfx
	api := &API{Store: st, Cfg: &config.Config{MachinesRequireFinanceAsset: true}, Finance: fakeFinance{assets: []clients.FixedAsset{
		{AssetRef: a, Description: "ROASTERY", Category: "Machinery", Status: "active"},
		{AssetRef: b, Description: "SPRAY DRYER", Category: "Machinery", Status: "under_construction"},
	}}}
	offered := func() string {
		w := callClaim(t, api, (*API).FinanceAssetOptions, http.MethodGet, "", nil)
		if w.Code != 200 {
			t.Fatalf("options: %d %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if o := offered(); !strings.Contains(o, a) || !strings.Contains(o, b) || !strings.Contains(o, `"required":true`) {
		t.Fatalf("options: %s", o)
	}
	create := func(ref string) (int, store.Asset, string) {
		w := callClaim(t, api, (*API).CreateAsset, http.MethodPost,
			`{"section_id":"`+sec.ID.String()+`","tag":"typed","category":"roaster","finance_asset_ref":"`+ref+`"}`, nil)
		var m store.Asset
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m, w.Body.String()
	}
	code, m, raw := create(a)
	if code != 201 || m.Tag != a || m.Name != "ROASTERY" || m.FinanceAssetRef == nil || *m.FinanceAssetRef != a {
		t.Fatalf("create: %d %s", code, raw)
	}
	if o := offered(); strings.Contains(o, a) || !strings.Contains(o, b) {
		t.Fatalf("a registered asset is still offered: %s", o)
	}
	if code, _, raw := create(a); code != 409 {
		t.Fatalf("one asset, two machines: %d %s", code, raw)
	}
	// The link stays; sending it back unchanged is fine.
	other := b
	if _, err := st.PatchAsset(ctx, a, store.AssetPatch{FinanceAssetRef: &other}); !errors.Is(err, store.ErrBadInput) {
		t.Fatalf("relink: %v", err)
	}
	name := "Roaster 1"
	if got, err := st.PatchAsset(ctx, a, store.AssetPatch{Name: &name, FinanceAssetRef: &a}); err != nil || got.Name != name || *got.FinanceAssetRef != a {
		t.Fatalf("patch: %+v %v", got, err)
	}
}
