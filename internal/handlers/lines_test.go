package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"iag-mes/backend/internal/config"
	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/events"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/outbox"
	"iag-mes/backend/internal/store"
)

func TestLines(t *testing.T) {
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
	bus := events.New(events.Config{Brokers: []string{"127.0.0.1:1"}, Enabled: true, ProductionTopic: "p", OperationsTopic: "o"})
	bus.SetOutbox(outbox.NewStore(pool))
	st.SetEventBus(bus)
	// The line production was last told a machine is on, and how often.
	told := func(tag string) (line string, times int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
			SELECT COALESCE((array_agg(payload->'data'->>'line_code' ORDER BY id DESC))[1], '?'), count(*)
			FROM mes_event_outbox WHERE event_type = 'mes.asset.updated' AND payload->'data'->>'tag' = $1`, tag).Scan(&line, &times); err != nil {
			t.Fatal(err)
		}
		return
	}
	// What production was last told about a line, and how often.
	toldLine := func(code string) (event, name string, steps, times int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
			SELECT COALESCE((array_agg(event_type ORDER BY id DESC))[1], '?'), COALESCE((array_agg(payload->'data'->'line'->>'name' ORDER BY id DESC))[1], ''),
			       COALESCE((array_agg(jsonb_array_length(payload->'data'->'line'->'steps') ORDER BY id DESC))[1], 0), count(*)
			FROM mes_event_outbox WHERE event_type IN ('mes.line.saved', 'mes.line.removed') AND event_key = $1`, code).Scan(&event, &name, &steps, &times); err != nil {
			t.Fatal(err)
		}
		return
	}
	sfx := uuid.NewString()[:6]
	park, other := "ln-"+sfx, "lo-"+sfx
	floor := map[string]uuid.UUID{}
	for _, code := range []string{park, other} {
		if _, err := st.CreatePlant(ctx, store.Plant{Code: code, Name: "Factory " + code}); err != nil {
			t.Fatal(err)
		}
		// The same floor code in both factories: they are different floors.
		sec, err := st.CreateSection(ctx, code, store.Section{Code: "r1", Name: "Roastery 1", LineType: "roasting"})
		if err != nil {
			t.Fatal(err)
		}
		floor[code] = sec.ID
	}
	machine := func(plant, name string) string {
		t.Helper()
		tag := name + "-" + sfx
		if _, err := st.CreateAsset(ctx, floor[plant], store.Asset{Tag: tag, Name: name, Category: "Other", Criticality: "C"}); err != nil {
			t.Fatal(err)
		}
		return tag
	}
	rst1, rst2, silo, grd, pka, pkb := machine(park, "RST1"), machine(park, "RST2"), machine(park, "SILO"), machine(park, "GRD"), machine(park, "PKA"), machine(park, "PKB")
	away := machine(other, "AWAY")

	api := &API{Store: st, Cfg: &config.Config{}}
	call := func(h func(*API, *gin.Context), code string, in any, want int, says string) store.Line {
		t.Helper()
		body, _ := json.Marshal(in)
		w := callClaim(t, api, h, http.MethodPost, string(body), gin.Params{{Key: "code", Value: code}})
		if w.Code != want && !(want == 204 && w.Code == 200) || !strings.Contains(w.Body.String(), says) {
			t.Fatalf("got %d %s, want %d %q", w.Code, w.Body.String(), want, says)
		}
		var l store.Line
		_ = json.Unmarshal(w.Body.Bytes(), &l)
		return l
	}
	save := (*API).SaveLine
	step := func(name string, machines ...string) store.LineStepInput {
		return store.LineStepInput{Name: name, Machines: machines}
	}
	line := func(name, kind string, steps ...store.LineStepInput) store.LineInput {
		return store.LineInput{Name: name, Kind: kind, PlantCode: park, SectionCode: "r1", Steps: steps}
	}

	ground := call(save, "", line("Ground packaging", "packaging", step("Pack", pka)), 201, `"counts_output":true`)
	whole := call(save, "", line("Whole bean packaging", "packaging", step("Pack", pkb)), 201, "LINE-")

	roast, silos, grind := step("Roast", rst1, rst2), step("Silos", silo), step("Grind", grd)
	roast.CountsOutput, roast.OwnProducts, silos.IsStorage, grind.TakesPart = true, true, true, true
	silos.Feeds, grind.Feeds = []string{whole.Code}, []string{ground.Code}
	in := line("Production", "production", roast, silos, grind)
	prod := call(save, "", in, 201, "")
	if len(prod.Steps) != 3 || len(prod.Steps[0].Machines) != 2 || !prod.Steps[0].CountsOutput || !prod.Steps[0].OwnProducts || prod.Steps[1].OwnProducts || prod.Steps[2].CountsOutput ||
		!prod.Steps[1].IsStorage || !prod.Steps[2].TakesPart || prod.Steps[2].Feeds[0].Code != ground.Code || prod.SectionName != "Roastery 1" {
		t.Fatalf("saved line: %+v", prod)
	}
	if g := call((*API).GetLine, ground.Code, nil, 200, ""); len(g.FedBy) != 1 || g.FedBy[0].Step != "Grind" || g.FedBy[0].Code != prod.Code {
		t.Fatalf("fed by: %+v", g.FedBy)
	}

	// What a line cannot be.
	bad := func(in store.LineInput, want int, says string) { t.Helper(); call(save, "", in, want, says) }
	bad(line("", "production", step("A")), 400, "name")
	bad(line("X", "mixing", step("A")), 400, "kind must be one of")
	bad(line("X", "production"), 400, "at least one step")
	bad(line("X", "production", step("A"), step("a")), 400, "two steps")
	bad(line("X", "production", step("A", away)), 400, "another factory")
	bad(line("X", "production", step("A", "nope")), 400, "no machine nope")
	bad(line("X", "production", step("A", grd)), 409, "already on Production")
	bad(line("X", "production", step("A", grd, grd)), 400, "twice")
	bad(store.LineInput{Name: "X", Kind: "production", PlantCode: park, SectionCode: "zz", Steps: in.Steps}, 400, "shop floor")
	two := []store.LineStepInput{{Name: "A", CountsOutput: true}, {Name: "B", CountsOutput: true}}
	bad(line("X", "production", two...), 400, "only one step")

	// A circle, directly and through another line.
	loop := step("Pack", pka)
	loop.Feeds = []string{prod.Code}
	back := line("Ground packaging", "packaging", loop)
	back.Version = ground.Version
	call(save, ground.Code, back, 400, "circle")
	loop.Feeds = []string{ground.Code}
	back.Steps = []store.LineStepInput{loop}
	call(save, ground.Code, back, 400, "cannot feed itself")

	// A refused save leaves the line as it was; an old copy is refused.
	if g := call((*API).GetLine, ground.Code, nil, 200, ""); g.Version != ground.Version || len(g.Steps[0].Machines) != 1 {
		t.Fatalf("a refused save changed the line: %+v", g)
	}
	in.Version, in.Name = prod.Version, "Roast and grind"
	in.Steps[0].Machines = []string{rst1}
	prod = call(save, prod.Code, in, 200, "Roast and grind")
	if len(prod.Steps[0].Machines) != 1 {
		t.Fatalf("machine not taken off: %+v", prod.Steps[0])
	}
	call(save, prod.Code, in, 409, "somebody else")
	if l, _ := told(rst2); l != "" {
		t.Fatalf("taken off the line, production still has it on %q", l)
	}
	if l, n := told(rst1); l != prod.Code || n != 1 {
		t.Fatalf("stayed on the line: told %q, %d times", l, n)
	}
	if err := st.PublishLines(ctx); err != nil {
		t.Fatal(err)
	}
	if l, n := told(grd); l != prod.Code || n != 2 {
		t.Fatalf("catch-up: told %q, %d times", l, n)
	}

	// Saved twice and refused once since, then caught up.
	if e, name, steps, n := toldLine(prod.Code); e != "mes.line.saved" || name != "Roast and grind" || steps != 3 || n != 3 {
		t.Fatalf("line told: %s %q, %d steps, %d times", e, name, steps, n)
	}

	// The register keeps lines whole.
	if _, err := st.RequestMachineRemoval(ctx, rst1, "Sold", store.Person{Name: "A", ID: "a"}); err == nil || !strings.Contains(err.Error(), "Roast and grind") {
		t.Fatalf("deleted a machine on a line: %v", err)
	}
	to := floor[other]
	if _, err := st.PatchAsset(ctx, rst1, store.AssetPatch{SectionID: &to}); err == nil || !strings.Contains(err.Error(), "Roast and grind") {
		t.Fatalf("moved a machine on a line to another factory: %v", err)
	}
	if err := st.DeleteSection(ctx, park, "r1"); err == nil {
		t.Fatal("deleted a floor with lines")
	}

	// Two people putting one free machine on two lines: one of them wins.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = st.SaveLine(ctx, "", line("Race", "production", step("Roast", rst2)), "t")
		}()
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("both or neither got the machine: %v / %v", errs[0], errs[1])
	}

	call((*API).DeleteLine, ground.Code, nil, 409, "feeds this line")
	call((*API).DeleteLine, prod.Code, nil, 204, "")
	if l, _ := told(grd); l != "" {
		t.Fatalf("line deleted, production still has its machine on %q", l)
	}
	if e, _, _, _ := toldLine(prod.Code); e != "mes.line.removed" {
		t.Fatalf("line deleted, production told %s", e)
	}
	call((*API).DeleteLine, ground.Code, nil, 204, "")
	call((*API).GetLine, ground.Code, nil, 404, "")
	call((*API).DeleteLine, ground.Code, nil, 404, "")
	// Gone, but a packing run that quotes its number can still be named.
	kept, err := st.RemovedLines(ctx, park)
	if err != nil || len(kept) != 2 || kept[0].Name != "Roast and grind" && kept[1].Name != "Roast and grind" {
		t.Fatalf("removed lines: %+v %v", kept, err)
	}
	// Its machines are free, and the next line does not take its number.
	next := call(save, "", line("Next", "production", step("Roast", grd)), 201, "")
	for _, k := range kept {
		if k.Code == next.Code {
			t.Fatalf("number %s was used again", k.Code)
		}
	}
	if err := st.DeleteLine(ctx, next.Code, "t"); err != nil {
		t.Fatal(err)
	}
	if all, err := st.ListLines(ctx, park); err != nil || len(all) != 2 {
		t.Fatalf("lines left: %d %v", len(all), err)
	}
	if none, err := st.ListLines(ctx, other); err != nil || len(none) != 0 {
		t.Fatalf("other factory: %d %v", len(none), err)
	}
}
