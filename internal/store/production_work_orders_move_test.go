package store

import (
	"context"
	"testing"

	"iag-mes/backend/migrations"
)

// The rows the Production app filed as 'production' work orders become
// maintenance's corrective jobs, keep everything else, say where they came
// from, and the move can run twice.
func TestProductionWorkOrdersMoveToMaintenance(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	sql, err := migrations.FS.ReadFile("018_production_work_orders_to_maintenance.sql")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM mes_work_orders WHERE num LIKE 'MOVE-T-%'`)
	})
	_, err = st.pool.Exec(ctx, `
		INSERT INTO mes_work_orders (num, title, asset_tag, wo_type, status, attrs) VALUES
		  ('MOVE-T-1', 'Batch AA',  'ROASTER-1', 'production',  'completed', '{"recipe":"Espresso"}'),
		  ('MOVE-T-2', 'Batch PB',  '',          ' Production ', 'open',      '{}'),
		  ('MOVE-T-3', 'Belt swap', 'ROASTER-1', 'breakdown',   'open',      '{}')`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := st.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}
	rows, err := st.pool.Query(ctx, `
		SELECT num, wo_type, status, COALESCE(attrs->>'moved_from',''), COALESCE(attrs->>'recipe','')
		FROM mes_work_orders WHERE num LIKE 'MOVE-T-%' ORDER BY num`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct{ num, typ, status, from, recipe string }
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.num, &r.typ, &r.status, &r.from, &r.recipe); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	want := []row{
		{"MOVE-T-1", "corrective", "completed", "production", "Espresso"},
		{"MOVE-T-2", "corrective", "open", "production", ""},
		{"MOVE-T-3", "breakdown", "open", "", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
