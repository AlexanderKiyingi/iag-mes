package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"iag-mes/backend/internal/store"
)

// RollupKPIs computes simple plant KPI snapshots from asset OEE and open work orders.
//
// mes_assets.oee_pct is no longer typed by hand: iag-production computes
// OEE per asset from its run time log and outputs and the consumer writes
// it here on every production.measures.rolled_up (see
// store.ApplyProductionRollup). OEE-01 is therefore the plant average of
// production's figures.
func RollupKPIs(ctx context.Context, st *store.Store, plantCode string) (int, error) {
	return forPlants(ctx, st, plantCode, rollupPlantKPIs)
}

// forPlants runs a per-factory job for the one named, or for every factory.
func forPlants(ctx context.Context, st *store.Store, plantCode string, job func(context.Context, *store.Store, string) (int, error)) (int, error) {
	if plantCode != "" {
		return job(ctx, st, plantCode)
	}
	plants, err := st.ListPlants(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	var errs []error
	for _, p := range plants {
		n, err := job(ctx, st, p.Code)
		total += n
		if err != nil {
			errs = append(errs, fmt.Errorf("factory %s: %w", p.Code, err))
		}
	}
	return total, errors.Join(errs...)
}

func rollupPlantKPIs(ctx context.Context, st *store.Store, plantCode string) (int, error) {
	assets, err := st.ListAssets(ctx, store.AssetFilter{PlantCode: plantCode})
	if err != nil {
		return 0, err
	}
	if len(assets) == 0 {
		return 0, nil
	}
	var sum float64
	var count int
	for _, a := range assets {
		if a.OEEPct != nil {
			sum += *a.OEEPct
			count++
		}
	}
	if count == 0 {
		return 0, nil
	}
	avg := sum / float64(count)
	pc := plantCode
	if err := st.RecordKPISnapshot(ctx, store.KPISnapshot{
		KPICode:    "OEE-01",
		PlantCode:  &pc,
		Value:      avg,
		RecordedAt: time.Now().UTC(),
	}); err != nil {
		return 0, err
	}
	openWOs, err := st.ListWorkOrders(ctx, "open", 1000)
	if err != nil {
		return 0, err
	}
	if err := st.RecordKPISnapshot(ctx, store.KPISnapshot{
		KPICode:    "SCH-01",
		PlantCode:  &pc,
		Value:      scheduleAttainment(len(openWOs)),
		RecordedAt: time.Now().UTC(),
	}); err != nil {
		return 0, err
	}
	written := 2
	since := time.Now().UTC().AddDate(0, 0, -90)
	reliability, err := st.ReliabilityByPlant(ctx, plantCode, since)
	if err == nil && len(reliability) > 0 {
		var mtbfSum float64
		var availSum float64
		for _, r := range reliability {
			mtbfSum += r.MTBFHours
			availSum += r.AvailabilityPct
		}
		n := float64(len(reliability))
		now := time.Now().UTC()
		if err := st.RecordKPISnapshot(ctx, store.KPISnapshot{
			KPICode: "MTBF-01", PlantCode: &pc, Value: mtbfSum / n, RecordedAt: now,
		}); err == nil {
			written++
		}
		if err := st.RecordKPISnapshot(ctx, store.KPISnapshot{
			KPICode: "AVAIL-01", PlantCode: &pc, Value: availSum / n, RecordedAt: now,
		}); err == nil {
			written++
		}
	}
	losses, err := st.SixBigLosses(ctx, plantCode, since)
	if err == nil {
		var totalMin float64
		for _, l := range losses {
			totalMin += l.Minutes
		}
		if err := st.RecordKPISnapshot(ctx, store.KPISnapshot{
			KPICode: "DWT-01", PlantCode: &pc, Value: totalMin, RecordedAt: time.Now().UTC(),
		}); err == nil {
			written++
		}
	}
	return written, nil
}

func scheduleAttainment(openWOs int) float64 {
	if openWOs <= 5 {
		return 95
	}
	if openWOs <= 10 {
		return 88
	}
	return 78
}

// EvaluateTelemetryAlerts creates alerts when vibration exceeds threshold.
// EvaluateTelemetryAlerts applies the active alert rules (mes_alert_rules,
// "metric op number") to recent sensor readings. A breach raises a fault
// report — once per machine and rule while it is open — which maintenance
// triages like any other. It used to raise a fresh alert on every run for
// as long as a reading stayed high, and only for vibration over 4.0.
func EvaluateTelemetryAlerts(ctx context.Context, st *store.Store) (int, error) {
	return st.EvaluateConditionRules(ctx, time.Now().UTC())
}
