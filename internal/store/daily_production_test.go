package store

import (
	"context"
	"testing"
	"time"
)

// The report answered 500 on every call: Postgres read the day as an interval.
func TestDailyProductionSummaryReadsOneDay(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const plant = "daily-report-test"
	clean := func() { _, _ = s.pool.Exec(ctx, `DELETE FROM mes_kpi_snapshots WHERE plant_code = $1`, plant) }
	clean()
	t.Cleanup(clean)
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO mes_kpi_definitions (code, name) VALUES ('PROD_PRODUCT_KG', 'Product') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	// Local midnight in Kampala is 21:00 UTC the evening before.
	for at, kg := range map[string]float64{
		"2026-09-15T21:00:00Z": 100,
		"2026-09-16T21:00:00Z": 322,
		"2026-09-17T21:00:00Z": 900,
	} {
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO mes_kpi_snapshots (kpi_code, value, source, scope_type, plant_code, recorded_at)
			VALUES ('PROD_PRODUCT_KG', $1, 'production', 'plant', $2, $3::timestamptz)`, kg, plant, at); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.DailyProductionSummary(ctx, plant, time.Date(2026, 9, 17, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got["output_kg"] != 322.0 || got["date"] != "2026-09-17" {
		t.Errorf("summary = %v, want 322 kg on 2026-09-17", got)
	}
}
