package store

import (
	"errors"
	"testing"
	"time"
)

// The work request form: when it happened, how long it lasted and who saw it.
func TestWorkRequestRecordsTheStop(t *testing.T) {
	st, ctx := phase2Store(t)
	stops := func(tag string) (n int, kind, by string, mins, kg float64, open bool) {
		t.Helper()
		err := st.Pool().QueryRow(ctx, `
			SELECT COUNT(*), COALESCE(MAX(category),''), COALESCE(MAX(operator_ref),''),
			       COALESCE(MAX(EXTRACT(EPOCH FROM COALESCE(ended_at, NOW()) - started_at)/60),0)::float8,
			       COALESCE(MAX(kg_lost),0)::float8, COALESCE(BOOL_OR(ended_at IS NULL), FALSE)
			FROM mes_downtime_events WHERE asset_tag=$1`, tag).Scan(&n, &kind, &by, &mins, &kg, &open)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	ago := func(m int) *time.Time { v := time.Now().Add(-time.Duration(m) * time.Minute); return &v }

	// Over already: a stop of that length, and the machine is not down now.
	_, tag := machine(t, st, ctx)
	r, err := st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Mechanical fault", Category: "Quality stop", ReportedBy: "Ann", HappenedAt: ago(90), MinutesLost: 30, MaterialLostKg: 4}, "clerk")
	if err != nil {
		t.Fatal(err)
	}
	if r.Severity != "warn" || r.Attrs["reported_by"] != "Ann" || r.Attrs["entered_by"] != "clerk" || r.Attrs["category"] != "Quality stop" || r.Attrs["minutes_lost"] != 30.0 || r.Attrs["downtime_event_id"] == nil {
		t.Fatalf("report: %+v", r)
	}
	if n, kind, by, mins, kg, open := stops(tag); n != 1 || kind != "Quality stop" || by != "Ann" || int(mins+.5) != 30 || kg != 4 || open {
		t.Fatalf("over: %d %s %s %v %v %v", n, kind, by, mins, kg, open)
	}
	if a, _ := st.GetAssetByTag(ctx, tag); a.Status == "down" {
		t.Fatal("a stop that is over does not take the machine down")
	}

	// Still stopped: counted from when it happened, not from now.
	_, tag = machine(t, st, ctx)
	if r, err = st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Seized", HappenedAt: ago(60), MachineStopped: true}, "op"); err != nil || r.Severity != "crit" {
		t.Fatalf("still: %+v %v", r, err)
	}
	if n, kind, _, mins, _, open := stops(tag); n != 1 || kind != "breakdown" || int(mins+.5) != 60 || !open {
		t.Fatalf("still: %d %s %v %v", n, kind, mins, open)
	}

	// Still running: no stop at all.
	_, tag = machine(t, st, ctx)
	if _, err = st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Noisy", HappenedAt: ago(5)}, "op"); err != nil {
		t.Fatal(err)
	}
	if n, _, _, _, _, _ := stops(tag); n != 0 {
		t.Fatalf("a machine that kept running has %d stops", n)
	}
	for name, in := range map[string]FaultReportInput{
		"to come":   {HappenedAt: ago(-60)},
		"too long":  {HappenedAt: ago(10), MinutesLost: 60},
		"below nil": {MinutesLost: -1},
	} {
		in.AssetTag, in.Title = tag, "x"
		if _, err := st.CreateFaultReport(ctx, in, "op"); !errors.Is(err, ErrBadInput) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
