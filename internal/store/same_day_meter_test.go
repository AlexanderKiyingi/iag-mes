package store

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"iag-mes/backend/migrations"
)

// Readings entered by date alone carry the same time. The last one entered is
// the last reading.
func TestSameDayReadingsCompareWithTheLastEntered(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	noon := time.Now().Add(-26 * time.Hour).Truncate(time.Hour)
	read := func(v float64, reset bool) error {
		_, err := st.RecordMeterReading(ctx, tag, MeterReadingInput{Value: v, RecordedAt: &noon, Reset: reset})
		return err
	}
	for _, v := range []float64{100, 120} {
		if err := read(v, false); err != nil {
			t.Fatalf("%v h: %v", v, err)
		}
	}
	if err := read(110, false); !errors.Is(err, ErrBadInput) {
		t.Fatalf("110 h after 120 h: %v, want a refusal", err)
	}
	// A replaced meter starts again, also on the same day.
	if err := read(5, true); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if err := read(20, false); err != nil {
		t.Fatalf("20 h after a reset to 5 h: %v", err)
	}
	if p, err := st.latestMeter(ctx, tag, nil); err != nil || p.Value != 20 {
		t.Fatalf("latest = %+v, %v; want 20", p, err)
	}
}

// Migration 023 restores a date only from a record made with the report.
func TestFaultReportDatesComeBackFromTheirRecords(t *testing.T) {
	st, ctx := busStore(t) // leaves the notices in the outbox, as prod does
	_, tag := machine(t, st, ctx)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	report := func(title string, stopped bool) uuid.UUID {
		t.Helper()
		a, err := st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: title, MachineStopped: stopped}, "QA")
		if err != nil {
			t.Fatalf("report: %v", err)
		}
		return a.ID
	}
	at := time.Date(2026, 11, 3, 8, 15, 0, 0, time.UTC)
	stopped, noticed, twice, twiceAgain := report("stopped", true), report("noticed", false), report("twice", false), report("twice", false)
	unknown := report("unknown", false)
	exec(`UPDATE mes_downtime_events SET created_at=$1 WHERE attrs->>'fault_report_id'=$2`, at, stopped.String())
	exec(`UPDATE mes_event_outbox SET created_at=$1 WHERE event_key=$2`, at.Add(time.Second), tag)
	exec(`DELETE FROM mes_event_outbox WHERE event_key=$1 AND payload::text LIKE '%unknown%'`, tag)
	exec(`UPDATE mes_alerts SET occurred_at='0001-01-01 00:00:00+00' WHERE attrs->>'asset_tag'=$1`, tag)
	dated := report("dated already", false)

	sql, err := migrations.FS.ReadFile("023_fault_report_dates.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		exec(string(sql))
	}
	got := func(id uuid.UUID) (v time.Time) {
		t.Helper()
		if err := st.pool.QueryRow(ctx, `SELECT occurred_at FROM mes_alerts WHERE id=$1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := got(stopped); !v.Equal(at) {
		t.Errorf("stoppage: %v, want %v", v, at)
	}
	if v := got(noticed); !v.Equal(at.Add(time.Second)) {
		t.Errorf("notice: %v, want %v", v, at.Add(time.Second))
	}
	for name, id := range map[string]uuid.UUID{"same title twice": twice, "same title again": twiceAgain, "no record": unknown} {
		if v := got(id); v.Year() != 1 {
			t.Errorf("%s: %v, want it left alone", name, v)
		}
	}
	if v := got(dated); time.Since(v) > time.Hour {
		t.Errorf("a dated report changed to %v", v)
	}
}
