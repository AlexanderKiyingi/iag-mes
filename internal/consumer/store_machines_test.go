package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/events"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/outbox"
	"iag-mes/backend/internal/store"
)

// A machine leaves the store, waits for a shop floor, is installed and
// commissioned, and Finance hears about it.
func TestAMachineFromStoresIsInstalledAndCommissioned(t *testing.T) {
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
	bus := events.New(events.Config{Enabled: true, Brokers: []string{"127.0.0.1:1"}})
	bus.SetOutbox(outbox.NewStore(pool))
	st.SetEventBus(bus)
	c := New(Config{}, st)

	sfx := uuid.NewString()[:6]
	start := time.Now().UTC()
	send := func(c *Consumer, kind, tag string, after time.Duration, extra map[string]any) {
		t.Helper()
		data := map[string]any{"asset_tag": tag, "to_department": "Maintenance", "item_name": "Coffee roaster", "serial_no": "S1", "custodian": "Okello", "fixed_asset": true}
		for k, v := range extra {
			data[k] = v
		}
		raw, _ := json.Marshal(map[string]any{"type": "warehouse.asset." + kind, "time": start.Add(after).Format(time.RFC3339Nano), "data": data})
		if err := c.handleMessage(ctx, "iag.operations", raw); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	waiting := func(tag string) bool {
		t.Helper()
		all, err := st.StoreMachines(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(all, func(m store.StoreMachine) bool { return m.Tag == tag })
	}

	// Not in use, not a fixed asset, or another department: nothing to install.
	tag := "SM1-" + sfx
	set := func(d ...store.Department) {
		t.Helper()
		if err := st.SetInstallDepartments(ctx, d, "Achan"); err != nil {
			t.Fatal(err)
		}
	}
	// The deployment's list applies until Settings has one; an empty saved
	// list turns the step off even so.
	clear := func() { _, _ = pool.Exec(context.Background(), `DELETE FROM mes_install_departments`) }
	clear()
	t.Cleanup(func() { clear() })
	st.SetDefaultInstallDepartments([]string{"MAINTENANCE"})
	byDefault := "SM0-" + sfx
	send(c, "checked_out", byDefault, 0, nil)
	if !waiting(byDefault) {
		t.Fatal("the deployment's list was not used")
	}
	set()
	send(c, "checked_out", tag, 0, nil)
	// Saved from Stores' list; a hand-over may carry the code or the name.
	set(store.Department{Code: "MAINT", Name: "Maintenance"})
	byCode := "SM4-" + sfx
	send(c, "checked_out", byCode, 0, map[string]any{"to_department": "maint"})
	if !waiting(byCode) {
		t.Fatal("a hand-over to the department's code was missed")
	}
	send(c, "checked_out", tag, 0, map[string]any{"fixed_asset": false})
	send(c, "checked_out", tag, 0, map[string]any{"to_department": "Finance"})
	if waiting(tag) {
		t.Fatal("listed something that is not a machine for Maintenance")
	}
	send(c, "checked_out", tag, time.Minute, nil)
	send(c, "checked_out", tag, time.Minute, nil)
	if !waiting(tag) {
		t.Fatal("the machine is not listed")
	}
	// Back to the store and out again; the first hand-over arriving late
	// changes nothing.
	send(c, "checked_in", tag, 2*time.Minute, nil)
	send(c, "checked_out", tag, time.Minute, nil)
	if waiting(tag) {
		t.Fatal("listed while it is in the store")
	}
	send(c, "checked_out", tag, 3*time.Minute, nil)
	if !waiting(tag) {
		t.Fatal("not listed after the second hand-over")
	}
	// The return overtaking its own hand-over.
	late := "SM2-" + sfx
	send(c, "checked_in", late, 2*time.Minute, nil)
	send(c, "checked_out", late, time.Minute, nil)
	if waiting(late) {
		t.Fatal("an old hand-over came back")
	}

	// Something that is not a machine is taken off, with a reason, for good.
	laptop := "SM3-" + sfx
	send(c, "checked_out", laptop, 0, nil)
	if err := st.DismissStoreMachine(ctx, laptop, " ", "Achan"); !errors.Is(err, store.ErrBadInput) {
		t.Fatalf("no reason: %v", err)
	}
	if err := st.DismissStoreMachine(ctx, laptop, "A laptop", "Achan"); err != nil {
		t.Fatal(err)
	}
	send(c, "checked_out", laptop, time.Hour, nil)
	if waiting(laptop) {
		t.Fatal("dismissed, and listed again")
	}
	if err := st.DismissStoreMachine(ctx, laptop, "again", "Achan"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("dismissed twice: %v", err)
	}

	// Registering it takes it off the list.
	if _, err := st.CreatePlant(ctx, store.Plant{Code: "sm-" + sfx, Name: "F"}); err != nil {
		t.Fatal(err)
	}
	sec, err := st.CreateSection(ctx, "sm-"+sfx, store.Section{Code: "r", Name: "R", LineType: "general"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAsset(ctx, sec.ID, store.Asset{Tag: tag, Name: "Coffee roaster", Category: "roaster", Status: "idle", FinanceAssetRef: &tag}); err != nil {
		t.Fatal(err)
	}
	if waiting(tag) {
		t.Fatal("still listed after it was registered")
	}
	num, err := st.NextWorkOrderNum(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWorkOrder(ctx, store.WorkOrder{Num: num, Title: "Install", AssetTag: tag, WOType: "installation"}); err != nil {
		t.Fatal(err)
	}

	commissioned := func(tag string) []map[string]any {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT payload->'data' FROM mes_event_outbox WHERE event_type = 'mes.asset.commissioned' AND event_key = $1`, tag)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []map[string]any
		for rows.Next() {
			var d map[string]any
			if err := rows.Scan(&d); err != nil {
				t.Fatal(err)
			}
			out = append(out, d)
		}
		return out
	}
	// commission completes the machine's commissioning job, by the button or by an edit.
	commission := func(num string, edit bool) {
		t.Helper()
		if _, err := st.RecordChecklist(ctx, num, []store.ChecklistEntry{{Index: 0, Result: "pass"}}, "Eng"); err != nil {
			t.Fatal(err)
		}
		for i, party := range store.HandoverParties {
			if _, err := st.SignHandover(ctx, num, party, []string{"A", "B", "C"}[i], store.HandoverInput{}); err != nil {
				t.Fatal(err)
			}
		}
		if edit {
			done := "completed"
			_, err = st.PatchWorkOrder(ctx, num, store.WorkOrderPatch{Status: &done})
		} else {
			_, err = st.CompleteWorkOrder(ctx, num)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.CompleteWorkOrder(ctx, num); err != nil {
		t.Fatal(err)
	}
	if ev := commissioned(tag); len(ev) != 0 {
		t.Fatalf("told Finance before the handover: %v", ev)
	}
	var com string
	if err := pool.QueryRow(ctx, `SELECT num FROM mes_work_orders WHERE asset_tag = $1 AND wo_type = 'commissioning'`, tag).Scan(&com); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PatchWorkOrder(ctx, com, store.WorkOrderPatch{Checklist: []any{"Runs"}}); err != nil {
		t.Fatal(err)
	}
	commission(com, false)
	ev := commissioned(tag)
	if len(ev) != 1 || ev[0]["finance_asset_ref"] != tag || ev[0]["work_order_num"] != com || ev[0]["commissioned_on"] != time.Now().UTC().Format("2006-01-02") {
		t.Fatalf("events = %v", ev)
	}

	// Completed by an edit, Finance hears too; a machine it does not list is
	// nobody's business.
	for _, tc := range []struct {
		linked bool
		want   int
	}{{true, 1}, {false, 0}} {
		tag := "SM4-" + uuid.NewString()[:6]
		a := store.Asset{Tag: tag, Name: "M", Category: "x", Status: "idle"}
		if tc.linked {
			a.FinanceAssetRef = &tag
		}
		if _, err := st.CreateAsset(ctx, sec.ID, a); err != nil {
			t.Fatal(err)
		}
		n, err := st.NextWorkOrderNum(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateWorkOrder(ctx, store.WorkOrder{Num: n, Title: "C", AssetTag: tag, WOType: "commissioning", Attrs: map[string]any{"checklist": []any{"Runs"}}}); err != nil {
			t.Fatal(err)
		}
		commission(n, true)
		if got := commissioned(tag); len(got) != tc.want {
			t.Errorf("linked %v: %v", tc.linked, got)
		}
	}
}
