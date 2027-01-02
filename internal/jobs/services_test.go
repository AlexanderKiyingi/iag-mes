package jobs

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"iag-mes/backend/internal/store"
)

func (r pmRig) procedure(tpl store.PMTemplate) *store.PMTemplate {
	r.t.Helper()
	out, err := r.st.CreatePMTemplate(r.ctx, tpl)
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r pmRig) team(name string) string {
	r.t.Helper()
	var id string
	if err := r.pool.QueryRow(r.ctx, `INSERT INTO mes_teams (name) VALUES ($1) RETURNING id::text`, name+" "+uuid.NewString()[:6]).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	return id
}

// A job raised by hand is the schedule's own: it carries the procedure, no
// second one is raised, and finishing it moves the schedule on.
func TestAJobRaisedByHandIsTheSchedulesJob(t *testing.T) {
	r := newPMRig(t)
	due := time.Now().UTC().Add(20 * 24 * time.Hour).Truncate(time.Second)
	tpl := r.procedure(store.PMTemplate{Name: "Grease", IntervalDays: 30, Checklist: []any{"Lock out", "10 mm bolts"}, Attrs: map[string]any{
		"fixed_dates": true, "safety": "Lock out first", "notes": "Use food grade grease", "estimated_hours": 4.0, "crew_size": 2.0,
		"parts": []any{map[string]any{"sku": "BRG-1", "qty": 2.0}}, "team_id": r.team("Engineering"),
	}})
	if !strings.HasPrefix(tpl.Code, "PROC-") {
		t.Fatalf("code %q", tpl.Code)
	}
	sch, err := r.st.CreatePMSchedule(r.ctx, store.PMSchedule{TemplateID: tpl.ID, AssetTag: r.tag, NextDueAt: due})
	if err != nil {
		t.Fatal(err)
	}
	wo, err := r.st.RaiseServiceJob(r.ctx, sch.ID, store.ServiceJob{Priority: "high", Description: "Noisy since Monday"}, "Amina")
	if err != nil {
		t.Fatal(err)
	}
	a := wo.Attrs
	if wo.Priority != "high" || !wo.DueAt.Equal(due) || a["pm_schedule"] != sch.Num || a["raised_by"] != "Amina" || a["safety"] != "Lock out first" ||
		a["description"] != "Use food grade grease\nNoisy since Monday" || a["estimatedHours"] != 4.0 || a["crew_size"] != 2.0 ||
		a["partsRequired"] != "2 × BRG-1" || len(a["checklist"].([]any)) != 2 || !strings.HasPrefix(a["team"].(string), "Engineering") {
		t.Fatalf("job: %+v", wo)
	}
	if _, err := r.st.RaiseServiceJob(r.ctx, sch.ID, store.ServiceJob{}, "Amina"); !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), wo.Num) {
		t.Fatalf("a second job: %v", err)
	}
	r.pool.Exec(r.ctx, `UPDATE mes_pm_schedules SET next_due_at = NOW() WHERE id = $1`, sch.ID)
	if n, _ := r.run(sch.ID); n != 1 {
		t.Fatalf("%d jobs for one service", n)
	}
	r.pool.Exec(r.ctx, `UPDATE mes_pm_schedules SET next_due_at = $2 WHERE id = $1`, sch.ID, due)
	if _, err := r.st.CompleteWorkOrder(r.ctx, wo.Num); err != nil {
		// A checklist has to be marked before a job is finished.
		done := "completed"
		r.pool.Exec(r.ctx, `UPDATE mes_work_orders SET attrs = attrs - 'checklist' WHERE num = $1`, wo.Num)
		if _, err := r.st.PatchWorkOrder(r.ctx, wo.Num, store.WorkOrderPatch{Status: &done}); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.next(sch.ID); got.LastDoneAt == nil || !got.NextDueAt.Equal(due.AddDate(0, 0, 30)) {
		t.Fatalf("after the job: %+v", got)
	}
}

func TestAServiceIsRaisedOnceWhenTwoAskAtOnce(t *testing.T) {
	r := newPMRig(t)
	sch := r.schedule(nil, time.Now())
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() { _, _ = r.st.RaiseServiceJob(r.ctx, sch.ID, store.ServiceJob{}, "x") })
	}
	wg.Wait()
	if n, _ := r.run(sch.ID); n != 1 {
		t.Fatalf("%d jobs", n)
	}
}

func TestAMachinesOwnTeamWinsOverTheProcedures(t *testing.T) {
	r := newPMRig(t)
	usual, own := r.team("Usual"), r.team("Own")
	tpl := r.procedure(store.PMTemplate{Name: "Oil", IntervalDays: 7, Attrs: map[string]any{"team_id": usual}})
	sch, err := r.st.CreatePMSchedule(r.ctx, store.PMSchedule{TemplateID: tpl.ID, AssetTag: r.tag, NextDueAt: time.Now(), Attrs: map[string]any{"team_id": own}})
	if err != nil {
		t.Fatal(err)
	}
	_, num := r.run(sch.ID)
	if wo, _ := r.st.GetWorkOrder(r.ctx, num); wo.Attrs["team_id"] != own {
		t.Fatalf("went to %v", wo.Attrs["team_id"])
	}
	// Back to the usual team.
	if _, err := r.st.PatchPMSchedule(r.ctx, sch.ID, store.PMSchedulePatch{Attrs: map[string]any{"team_id": "", "assignee": ""}}); err != nil {
		t.Fatal(err)
	}
	c := "cancelled"
	r.st.PatchWorkOrder(r.ctx, num, store.WorkOrderPatch{Status: &c})
	wo, err := r.st.RaiseServiceJob(r.ctx, sch.ID, store.ServiceJob{}, "x")
	if err != nil || wo.Attrs["team_id"] != usual {
		t.Fatalf("%v %v", wo, err)
	}
}

// By running hours alone: no date, no job until the hours run out.
func TestAServiceByRunningHoursAloneHasNoDate(t *testing.T) {
	r := newPMRig(t)
	tpl := r.procedure(store.PMTemplate{Name: "250 h", Attrs: map[string]any{"interval_hours": 250.0}})
	sch, err := r.st.CreatePMSchedule(r.ctx, store.PMSchedule{TemplateID: tpl.ID, AssetTag: r.tag, NextDueAt: time.Now()})
	if err != nil || !sch.NextDueAt.IsZero() {
		t.Fatalf("%+v %v", sch, err)
	}
	if n, _ := r.run(sch.ID); n != 0 {
		t.Fatalf("%d jobs before any reading", n)
	}
	now := time.Now().UTC()
	read := func(v float64, ago time.Duration) {
		if _, err := r.pool.Exec(r.ctx, `INSERT INTO mes_telemetry_timeseries (asset_tag, metric, value, unit, recorded_at) VALUES ($1,$2,$3,'h',$4)`,
			r.tag, store.MeterMetric, v, now.Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	read(1000, 72*time.Hour)
	read(1260, time.Minute)
	n, num := r.run(sch.ID)
	if n != 1 || r.next(sch.ID).Status != "overdue" {
		t.Fatalf("%d jobs, %+v", n, r.next(sch.ID))
	}
	if _, err := r.st.CompleteWorkOrder(r.ctx, num); err != nil {
		t.Fatal(err)
	}
	if got := r.next(sch.ID); got.Status != "scheduled" || !got.NextDueAt.IsZero() {
		t.Fatalf("after: %+v", got)
	}
	when := now.AddDate(0, 0, 3)
	if _, err := r.st.PatchPMSchedule(r.ctx, sch.ID, store.PMSchedulePatch{NextDueAt: &when}); !errors.Is(err, store.ErrBadInput) {
		t.Fatalf("a date on it: %v", err)
	}
	// Days added later give it a date, and taking them away clears it.
	days := 30
	if _, err := r.st.PatchPMTemplate(r.ctx, tpl.ID, store.PMTemplatePatch{IntervalDays: &days}); err != nil || r.next(sch.ID).NextDueAt.Before(now.AddDate(0, 0, 29)) {
		t.Fatalf("%v %+v", err, r.next(sch.ID))
	}
	days = 0
	if _, err := r.st.PatchPMTemplate(r.ctx, tpl.ID, store.PMTemplatePatch{IntervalDays: &days}); err != nil || !r.next(sch.ID).NextDueAt.IsZero() {
		t.Fatalf("%v %+v", err, r.next(sch.ID))
	}
}

func TestWhatCannotBePlannedIsRefused(t *testing.T) {
	r := newPMRig(t)
	for name, tpl := range map[string]store.PMTemplate{
		"no name":         {IntervalDays: 30},
		"negative days":   {Name: "x", IntervalDays: -5},
		"never":           {Name: "x"},
		"not a real team": {Name: "x", IntervalDays: 1, Attrs: map[string]any{"team_id": uuid.NewString()}},
	} {
		if _, err := r.st.CreatePMTemplate(r.ctx, tpl); !errors.Is(err, store.ErrBadInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := r.st.CreatePMTemplate(r.ctx, store.PMTemplate{Name: "Tests", Attrs: map[string]any{"kind": "commissioning"}}); err != nil {
		t.Errorf("commissioning needs no interval: %v", err)
	}
	packers := r.procedure(store.PMTemplate{Name: "Jaws", AssetCategory: "Packer", IntervalDays: 30})
	roasters := r.procedure(store.PMTemplate{Name: "Drum", AssetCategory: " ROASTER", IntervalDays: 30})
	put := func(tpl *store.PMTemplate, tag string) error {
		_, err := r.st.CreatePMSchedule(r.ctx, store.PMSchedule{TemplateID: tpl.ID, AssetTag: tag, NextDueAt: time.Now()})
		return err
	}
	if err := put(packers, r.tag); !errors.Is(err, store.ErrBadInput) {
		t.Errorf("a packer's service on a roaster: %v", err)
	}
	if err := put(roasters, "NO-SUCH"); !errors.Is(err, store.ErrBadInput) {
		t.Errorf("an unknown machine: %v", err)
	}
	if err := put(roasters, r.tag); err != nil {
		t.Errorf("its own type: %v", err)
	}
	if err := put(roasters, r.tag); !errors.Is(err, store.ErrConflict) {
		t.Errorf("twice: %v", err)
	}
	other := "Packer"
	if _, err := r.st.PatchPMTemplate(r.ctx, roasters.ID, store.PMTemplatePatch{AssetCategory: &other}); !errors.Is(err, store.ErrConflict) {
		t.Errorf("another type while a roaster is on it: %v", err)
	}
	zero := 0
	if _, err := r.st.PatchPMTemplate(r.ctx, roasters.ID, store.PMTemplatePatch{IntervalDays: &zero}); !errors.Is(err, store.ErrBadInput) {
		t.Errorf("no days and no hours: %v", err)
	}
}
