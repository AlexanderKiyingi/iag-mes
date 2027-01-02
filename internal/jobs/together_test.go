package jobs

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"iag-mes/backend/internal/store"
)

const day = 24 * time.Hour

func (r pmRig) on(tpl *store.PMTemplate, due time.Time) *store.PMSchedule {
	r.t.Helper()
	sch, err := r.st.CreatePMSchedule(r.ctx, store.PMSchedule{TemplateID: tpl.ID, AssetTag: r.tag, NextDueAt: due})
	if err != nil {
		r.t.Fatal(err)
	}
	return sch
}

func (r pmRig) sync() {
	r.t.Helper()
	if _, _, err := SyncPreventiveMaintenance(r.ctx, r.st); err != nil {
		r.t.Fatal(err)
	}
}

// open is the live jobs on the machine.
func (r pmRig) open() []store.WorkOrder {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `SELECT num FROM mes_work_orders WHERE asset_tag = $1 AND status NOT IN ('completed','cancelled') ORDER BY created_at`, r.tag)
	if err != nil {
		r.t.Fatal(err)
	}
	var nums []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		nums = append(nums, n)
	}
	rows.Close()
	out := []store.WorkOrder{}
	for _, n := range nums {
		wo, err := r.st.GetWorkOrder(r.ctx, n)
		if err != nil {
			r.t.Fatal(err)
		}
		out = append(out, *wo)
	}
	return out
}

// finish marks every step and completes the job.
func (r pmRig) finish(num string) {
	r.t.Helper()
	wo, err := r.st.GetWorkOrder(r.ctx, num)
	if err != nil {
		r.t.Fatal(err)
	}
	steps, _ := wo.Attrs["checklist"].([]any)
	marks := []store.ChecklistEntry{}
	for i := range steps {
		marks = append(marks, store.ChecklistEntry{Index: i, Result: "pass"})
	}
	if len(marks) > 0 {
		if _, err := r.st.RecordChecklist(r.ctx, num, marks, "Amina"); err != nil {
			r.t.Fatal(err)
		}
	}
	if _, err := r.pool.Exec(r.ctx, `UPDATE mes_work_orders SET attrs = attrs || '{"signoff":{"technician":{"by":"Amina"}}}' WHERE num = $1`, num); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.CompleteWorkOrder(r.ctx, num); err != nil {
		r.t.Fatal(err)
	}
}

func (r pmRig) pair(join float64) (monthly, yearly *store.PMTemplate) {
	part := func(sku string, qty float64) map[string]any { return map[string]any{"sku": sku, "qty": qty} }
	monthly = r.procedure(store.PMTemplate{Name: "Monthly", IntervalDays: 30, Checklist: []any{"Lock out", "Grease"}, Attrs: map[string]any{
		"fixed_dates": true, "estimated_hours": 1.0, "crew_size": 1.0, "safety": "Wear gloves", "parts": []any{part("GRS", 1), part("FLT", 1)}}})
	yearly = r.procedure(store.PMTemplate{Name: "Yearly", IntervalDays: 365, Checklist: []any{"Lock out", "Change bearings"}, Attrs: map[string]any{
		"fixed_dates": true, "estimated_hours": 6.0, "crew_size": 2.0, "safety": "Isolate", "parts": []any{part("BRG", 2), part("GRS", 1)},
		"includes": []any{strings.ToLower(monthly.Code)}, "join_days": join}})
	return monthly, yearly
}

// Both due: one job with the work of both, and finishing it moves both on.
func TestOverlappingServicesAreOneJob(t *testing.T) {
	r := newPMRig(t)
	monthly, yearly := r.pair(7)
	now := time.Now().UTC().Truncate(time.Second)
	// The bigger one is due three days later: the smaller one waits.
	small, big := r.on(monthly, now.Add(-2*day)), r.on(yearly, now.Add(3*day))
	r.sync()
	if got := r.open(); len(got) != 0 {
		t.Fatalf("raised while waiting: %d", len(got))
	}
	if s := r.next(small.ID); s.Status != "scheduled" {
		t.Fatalf("waiting, so not late: %s", s.Status)
	}
	with, err := r.st.ServicesDoneTogether(r.ctx)
	if err != nil || with[small.ID].Schedule != big.Num || !with[small.ID].Waiting || with[small.ID].WorkOrder != "" {
		t.Fatalf("%v %+v", err, with[small.ID])
	}
	r.pool.Exec(r.ctx, `UPDATE mes_pm_schedules SET next_due_at = $2 WHERE id = $1`, big.ID, now.Add(time.Hour))
	r.sync()
	r.sync()
	jobs := r.open()
	if len(jobs) != 1 {
		t.Fatalf("%d jobs", len(jobs))
	}
	wo := jobs[0]
	steps := []string{}
	for _, s := range wo.Attrs["checklist"].([]any) {
		steps = append(steps, s.(string))
	}
	if !slices.Equal(steps, []string{"Lock out", "Change bearings", "Grease"}) || wo.Attrs["estimatedHours"] != 7.0 || wo.Attrs["crew_size"] != 2.0 ||
		wo.Attrs["partsRequired"] != "1 × FLT, 2 × BRG, 2 × GRS" || wo.Attrs["safety"] != "Isolate\nWear gloves" {
		t.Fatalf("job: %v %+v", steps, wo.Attrs)
	}
	if _, err := r.st.RaiseServiceJob(r.ctx, small.ID, store.ServiceJob{}, "x"); !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), wo.Num) {
		t.Fatalf("by hand meanwhile: %v", err)
	}
	// What it takes in can't be rewritten by an ordinary edit.
	if _, err := r.st.PatchWorkOrder(r.ctx, wo.Num, store.WorkOrderPatch{Attrs: map[string]any{"includes": []any{}}}); !errors.Is(err, store.ErrBadInput) {
		t.Fatalf("edited: %v", err)
	}
	r.finish(wo.Num)
	s, b := r.next(small.ID), r.next(big.ID)
	if s.LastDoneAt == nil || b.LastDoneAt == nil || !s.NextDueAt.Equal(now.Add(28*day)) || !b.NextDueAt.After(now.Add(360*day)) {
		t.Fatalf("after: %+v %+v", s, b)
	}
	r.sync()
	if got := r.open(); len(got) != 0 {
		t.Fatalf("%d raised again", len(got))
	}
}

// A smaller service with its own job open keeps it, and the bigger one leaves
// that work out. A paused one is left out too.
func TestABiggerServiceLeavesOutWhatIsAlreadyOpenOrPaused(t *testing.T) {
	r := newPMRig(t)
	monthly, yearly := r.pair(0)
	now := time.Now().UTC()
	small := r.on(monthly, now)
	r.sync()
	own := r.open()[0]
	big := r.on(yearly, now)
	r.sync()
	jobs := r.open()
	if len(jobs) != 2 || len(jobs[1].Attrs["checklist"].([]any)) != 2 || jobs[1].Attrs["includes"] != nil {
		t.Fatalf("%d jobs: %+v", len(jobs), jobs)
	}
	r.finish(jobs[1].Num)
	if got := r.next(small.ID); got.LastDoneAt != nil {
		t.Fatal("the smaller service was counted though its own job is open")
	}
	r.finish(own.Num)

	yes := true
	if _, err := r.st.PatchPMSchedule(r.ctx, small.ID, store.PMSchedulePatch{Paused: &yes}); err != nil {
		t.Fatal(err)
	}
	wo, err := r.st.RaiseServiceJob(r.ctx, big.ID, store.ServiceJob{}, "x")
	if err != nil || wo.Attrs["includes"] != nil {
		t.Fatalf("%v %+v", err, wo)
	}
}

// Calling off the bigger job leaves the smaller service to be raised on its own.
func TestCancellingTheBiggerJobFreesTheSmallerService(t *testing.T) {
	r := newPMRig(t)
	monthly, yearly := r.pair(0)
	now := time.Now().UTC()
	small, _ := r.on(monthly, now), r.on(yearly, now)
	r.sync()
	jobs := r.open()
	if len(jobs) != 1 {
		t.Fatalf("%d jobs", len(jobs))
	}
	off := "cancelled"
	if _, err := r.st.PatchWorkOrder(r.ctx, jobs[0].Num, store.WorkOrderPatch{Status: &off}); err != nil {
		t.Fatal(err)
	}
	r.sync()
	if n, _ := r.run(small.ID); n != 1 || len(r.open()) != 1 {
		t.Fatalf("the smaller service has %d jobs", n)
	}
}

// By running hours: the bigger one due by use takes the smaller one in.
func TestOverlapByRunningHours(t *testing.T) {
	r := newPMRig(t)
	small := r.procedure(store.PMTemplate{Name: "250 h", Attrs: map[string]any{"interval_hours": 250.0}})
	big := r.procedure(store.PMTemplate{Name: "1000 h", Attrs: map[string]any{"interval_hours": 1000.0, "includes": []any{small.Code}}})
	a, b := r.on(small, time.Time{}), r.on(big, time.Time{})
	for i, v := range []float64{0, 990} {
		at := time.Now().Add(time.Duration(i-2) * time.Hour)
		if _, err := r.st.RecordMeterReading(r.ctx, r.tag, store.MeterReadingInput{Value: v, RecordedAt: &at}); err != nil {
			t.Fatal(err)
		}
	}
	r.sync()
	jobs := r.open()
	if len(jobs) != 1 || jobs[0].Attrs["pm_schedule"] != b.Num {
		t.Fatalf("%d jobs", len(jobs))
	}
	r.finish(jobs[0].Num)
	r.sync()
	if got := r.open(); len(got) != 0 || r.next(a.ID).LastDoneAt == nil {
		t.Fatalf("%d raised again", len(got))
	}
}

func TestWhatAProcedureMayTakeIn(t *testing.T) {
	r := newPMRig(t)
	monthly, yearly := r.pair(0)
	packer := r.procedure(store.PMTemplate{Name: "Packer", IntervalDays: 7, AssetCategory: "packer"})
	refused := func(what string, err error, says string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	patch := func(t *store.PMTemplate, attrs map[string]any) error {
		_, err := r.st.PatchPMTemplate(r.ctx, t.ID, store.PMTemplatePatch{Attrs: attrs})
		return err
	}
	refused("unknown", patch(yearly, map[string]any{"includes": []any{"PROC-NO"}}), "there is no procedure")
	refused("itself", patch(yearly, map[string]any{"includes": []any{yearly.Code}}), "itself")
	refused("rarer", patch(monthly, map[string]any{"includes": []any{yearly.Code}}), "less often")
	refused("other machines", patch(yearly, map[string]any{"includes": []any{packer.Code}}), "type packer")
	refused("days", patch(yearly, map[string]any{"join_days": 2.5}), "whole number")
	rarer := 400
	_, err := r.st.PatchPMTemplate(r.ctx, monthly.ID, store.PMTemplatePatch{IntervalDays: &rarer})
	refused("made rarer", err, "less often")
	refused("deleted", r.st.DeletePMTemplate(r.ctx, monthly.ID.String()), "part of Yearly")
	same := 365
	if _, err := r.st.PatchPMTemplate(r.ctx, monthly.ID, store.PMTemplatePatch{IntervalDays: &same}); err != nil {
		t.Fatal(err)
	}
	refused("in a circle", patch(monthly, map[string]any{"includes": []any{yearly.Code}}), "already takes in")
	if err := patch(yearly, map[string]any{"includes": nil}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.DeletePMTemplate(r.ctx, monthly.ID.String()); err != nil {
		t.Fatal(err)
	}
}

func TestBothAskedForAtOnceIsStillOneServiceEach(t *testing.T) {
	r := newPMRig(t)
	monthly, yearly := r.pair(0)
	ids := []uuid.UUID{r.on(monthly, time.Now()).ID, r.on(yearly, time.Now()).ID}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() { _, _ = r.st.RaiseServiceJob(r.ctx, ids[i%2], store.ServiceJob{}, "x") })
	}
	wg.Wait()
	grease := 0
	for _, wo := range r.open() {
		if slices.Contains(wo.Attrs["checklist"].([]any), any("Grease")) {
			grease++
		}
	}
	if grease != 1 {
		t.Fatalf("the smaller service is in %d jobs", grease)
	}
}

func TestForecastCountsAnOverlapOnce(t *testing.T) {
	r := newPMRig(t)
	monthly, yearly := r.pair(5)
	now := time.Now().UTC()
	small, big := r.on(monthly, now.Add(10*day)), r.on(yearly, now.Add(42*day))
	f, err := r.st.MaintenanceForecast(r.ctx, now, now.Add(80*day), "")
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, it := range f.Items {
		switch it.ScheduleID {
		case small.ID:
			got = append(got, "small "+it.DueOn)
		case big.ID:
			got = append(got, "big "+it.DueOn)
			if *it.EstimatedHours != 7 || len(it.Parts) != 3 {
				t.Fatalf("%+v", it)
			}
		}
	}
	on := func(n int) string { return now.Add(time.Duration(n) * day).Format("2006-01-02") }
	// Day 40 is done with the yearly one on day 42; the calendar then goes on.
	if want := []string{"small " + on(10), "big " + on(42), "small " + on(70)}; !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}

// A failed step that asks for a repair gets one when the card is sent, once.
func TestAFailedStepRaisesItsRepair(t *testing.T) {
	r := newPMRig(t)
	tpl := r.procedure(store.PMTemplate{Name: "Check", IntervalDays: 30, Checklist: []any{"Guards fitted", map[string]any{"step": "Bearing temperature", "max": 70.0, "unit": "°C"}, "Belt"},
		Attrs: map[string]any{"team_id": r.team("Engineering")}})
	sch := r.on(tpl, time.Now())
	wo, err := r.st.RaiseServiceJob(r.ctx, sch.ID, store.ServiceJob{}, "Lead")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.ReceiveWorkOrder(r.ctx, wo.Num, "Amina", "Amina"); err != nil {
		t.Fatal(err)
	}
	hot := 82.0
	str := func(s string) *string { return &s }
	card := store.JobCardInput{WorkDone: str("Serviced"), MachineLeft: str("Running"), Labour: &[]store.JobCardLabour{{Technician: "Amina", Hours: 1}},
		Checklist: []store.ChecklistEntry{{Index: 0, Result: "pass"}, {Index: 1, Result: "fail", Reading: &hot, Note: "Too hot", Repair: "yes"}, {Index: 2, Result: "fail", Note: "Loose, tightened", Repair: "no"}}}
	if _, err := r.st.SaveJobCard(r.ctx, wo.Num, card, "Amina"); err != nil {
		t.Fatal(err)
	}
	if n := len(r.open()); n != 1 {
		t.Fatalf("saving for later raised a repair: %d open", n)
	}
	if _, err := r.st.SendJobCard(r.ctx, wo.Num, store.JobCardInput{}, "Amina"); err != nil {
		t.Fatal(err)
	}
	open := r.open()
	if len(open) != 1 {
		t.Fatalf("%d repairs", len(open))
	}
	fix := open[0]
	from, _ := fix.Attrs["found_on"].(map[string]any)
	if fix.WOType != "corrective" || fix.Title != "Repair: Bearing temperature" || from["work_order"] != wo.Num || from["step"] != 2.0 || fix.Attrs["team"] == nil ||
		!strings.Contains(fix.Attrs["description"].(string), "Reading: 82. It should be") || !strings.Contains(fix.Attrs["description"].(string), "Too hot") {
		t.Fatalf("%+v", fix)
	}
	done, _ := r.st.GetWorkOrder(r.ctx, wo.Num)
	if s := done.Attrs["checklist_results"].([]any)[1].(map[string]any); s["repair_order"] != fix.Num || done.Status != "completed" {
		t.Fatalf("step: %+v", s)
	}
	// Sent back, marked again and sent: still the one repair.
	if _, err := r.st.SendBackJobCard(r.ctx, wo.Num, "Say more", "Lead"); err != nil {
		t.Fatal(err)
	}
	again := store.JobCardInput{Checklist: []store.ChecklistEntry{{Index: 1, Result: "fail", Reading: &hot, Note: "Still hot", Repair: "yes"}}}
	if _, err := r.st.SendJobCard(r.ctx, wo.Num, again, "Amina"); err != nil {
		t.Fatal(err)
	}
	if n := len(r.open()); n != 1 {
		t.Fatalf("%d repairs after sending again", n)
	}
	// A card that can't be sent raises nothing.
	other, err := r.st.RaiseServiceJob(r.ctx, sch.ID, store.ServiceJob{}, "Lead")
	if err != nil {
		t.Fatal(err)
	}
	r.st.ReceiveWorkOrder(r.ctx, other.Num, "Amina", "Amina")
	before := len(r.open())
	card.WorkDone = nil
	if _, err := r.st.SendJobCard(r.ctx, other.Num, card, "Amina"); err == nil || len(r.open()) != before {
		t.Fatalf("refused card: %v, %d open", err, len(r.open()))
	}
}
