package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func newJob(t *testing.T, st *Store, ctx context.Context, tag string, attrs map[string]any) string {
	t.Helper()
	num := "WU-" + uuid.NewString()[:8]
	if _, err := st.CreateWorkOrder(ctx, WorkOrder{Num: num, Title: "Job", AssetTag: tag, WOType: "inspection",
		Priority: "medium", Status: "open", Attrs: attrs}); err != nil {
		t.Fatalf("create: %v", err)
	}
	return num
}

func setStatus(t *testing.T, st *Store, ctx context.Context, num, status string) {
	t.Helper()
	if _, err := st.PatchWorkOrder(ctx, num, WorkOrderPatch{Status: &status}); err != nil {
		t.Fatalf("%s to %s: %v", num, status, err)
	}
}

func machineStatus(t *testing.T, st *Store, ctx context.Context, tag string) (status string) {
	t.Helper()
	if err := st.pool.QueryRow(ctx, `SELECT status FROM mes_assets WHERE tag = $1`, tag).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func TestStepsMarkedTogetherAreAllKept(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	const steps = 12
	list := make([]any, steps)
	for i := range list {
		list[i] = "Step"
	}
	num := newJob(t, st, ctx, tag, map[string]any{"checklist": list})
	errs := make([]error, steps)
	var wg sync.WaitGroup
	for i := range steps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = st.RecordChecklist(ctx, num, []ChecklistEntry{{Index: i, Result: "pass"}}, "Tech")
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	wo, _ := st.GetWorkOrder(ctx, num)
	if got := len(checklistResultsOf(wo.Attrs)); got != steps {
		t.Fatalf("%d of %d steps kept", got, steps)
	}
}

func TestCompletingAgainChangesNothing(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	// A plain edit completes a job exactly as /complete does.
	num := newJob(t, st, ctx, tag, nil)
	setStatus(t, st, ctx, num, "completed")
	first, _ := st.GetWorkOrder(ctx, num)
	if first.CompletedAt == nil {
		t.Fatal("completed without a completion time")
	}
	again, err := st.CompleteWorkOrder(ctx, num)
	if err != nil || !again.CompletedAt.Equal(*first.CompletedAt) {
		t.Fatalf("second complete: %v, %v", again, err)
	}

	cancelled := newJob(t, st, ctx, tag, nil)
	setStatus(t, st, ctx, cancelled, "cancelled")
	if _, err := st.CompleteWorkOrder(ctx, cancelled); !errors.Is(err, ErrConflict) {
		t.Fatalf("completing a cancelled job: %v", err)
	}
}

func TestDecisionsAreNotWrittenByAnEdit(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	pending := map[string]any{"state": "pending", "requested_by": "Bob"}
	num := newJob(t, st, ctx, tag, map[string]any{"approval": pending})
	for _, k := range DecisionAttrs {
		_, err := st.PatchWorkOrder(ctx, num, WorkOrderPatch{Attrs: map[string]any{k: map[string]any{"state": "approved"}}})
		if !errors.Is(err, ErrBadInput) {
			t.Fatalf("%s by edit: %v", k, err)
		}
	}
	if _, err := st.PatchWorkOrder(ctx, num, WorkOrderPatch{Attrs: map[string]any{"approval": pending, "description": "x"}}); err != nil {
		t.Fatalf("sending the stored approval back: %v", err)
	}
	if _, err := st.StartWorkOrder(ctx, num); !errors.Is(err, ErrConflict) {
		t.Fatalf("started without approval: %v", err)
	}
	wo, _ := st.GetWorkOrder(ctx, num)
	if _, err := st.ApplyApprovalDecision(ctx, wo, true, "", "Alice"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	// The same decision made from a stale copy.
	if _, err := st.ApplyApprovalDecision(ctx, wo, false, "no", "Carol"); !errors.Is(err, ErrConflict) {
		t.Fatalf("decided twice: %v", err)
	}
	if _, err := st.StartWorkOrder(ctx, num); err != nil {
		t.Fatalf("start after approval: %v", err)
	}
}

func TestLiveJobsListFirstAndPagesReachEveryJob(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	if _, err := st.pool.Exec(ctx, `
		INSERT INTO mes_work_orders (num, title, asset_tag, wo_type, status, due_at, completed_at)
		SELECT 'PG-' || $1 || '-' || g, 'old', $1, 'preventive', 'completed', NOW() - interval '400 days', NOW()
		FROM generate_series(1, 210) g`, tag); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM mes_work_orders WHERE asset_tag = $1`, tag)
	})
	num := newJob(t, st, ctx, tag, nil)

	first, err := st.ListWorkOrders(ctx, "", 500)
	if err != nil || len(first) != 200 {
		t.Fatalf("limit 500 returned %d, %v", len(first), err)
	}
	seen, closed := map[string]bool{}, false
	for offset := 0; ; offset += 200 {
		rows, err := st.ListWorkOrdersOfType(ctx, "", "", 200, offset)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range rows {
			if seen[w.Num] {
				t.Fatalf("%s on two pages", w.Num)
			}
			seen[w.Num] = true
			if finished(w.Status) {
				closed = true
			} else if closed {
				t.Fatalf("live job %s listed after a finished one", w.Num)
			}
		}
		if len(rows) < 200 {
			break
		}
	}
	mine := 0
	for n := range seen {
		if n == num || len(n) > 3 && n[:3] == "PG-" {
			mine++
		}
	}
	if !seen[num] || mine != 211 {
		t.Fatalf("new job listed=%v, %d of 211 reached", seen[num], mine)
	}
}

func TestStopTimesAndMachineStatus(t *testing.T) {
	st, ctx := phase2Store(t)
	plant, tag := machine(t, st, ctx)
	before := time.Now().Add(-time.Minute)
	if _, err := st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Belt", MachineStopped: true}, "Op"); err != nil {
		t.Fatal(err)
	}
	stops, _ := st.ListDowntimeEvents(ctx, tag, "", 10, 0)
	if len(stops) != 1 || stops[0].StartedAt.Before(before) {
		t.Fatalf("stop from a fault report: %+v", stops)
	}
	second, err := st.CreateDowntimeEvent(ctx, DowntimeEvent{AssetTag: tag, Category: "breakdown", Reason: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EndDowntimeEvent(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if got := machineStatus(t, st, ctx, tag); got != "down" {
		t.Fatalf("one stop still open, machine %s", got)
	}
	ended, err := st.EndDowntimeEvent(ctx, stops[0].ID)
	if err != nil || machineStatus(t, st, ctx, tag) != "idle" {
		t.Fatalf("last stop ended, machine %s, %v", machineStatus(t, st, ctx, tag), err)
	}
	// Ended already: the time and the machine are left alone.
	if _, err := st.pool.Exec(ctx, `UPDATE mes_assets SET status = 'running' WHERE tag = $1`, tag); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EndDowntimeEvent(ctx, stops[0].ID); err != nil {
		t.Fatal(err)
	}
	var endedAt time.Time
	if err := st.pool.QueryRow(ctx, `SELECT ended_at FROM mes_downtime_events WHERE id = $1`, stops[0].ID).Scan(&endedAt); err != nil {
		t.Fatal(err)
	}
	if endedAt.Sub(*ended.EndedAt).Abs() > time.Millisecond || machineStatus(t, st, ctx, tag) != "running" {
		t.Fatalf("ended again: %v then %v, machine %s", ended.EndedAt, endedAt, machineStatus(t, st, ctx, tag))
	}

	// Planned work, upcoming or called off, is not a failure.
	for _, in := range []time.Duration{240 * time.Hour, -240 * time.Hour} {
		from, to := time.Now().Add(in), time.Now().Add(in+2*time.Hour)
		d, err := st.CreateDowntimeEvent(ctx, DowntimeEvent{AssetTag: tag, Category: "planned_maintenance",
			State: "scheduled", PlannedStart: &from, PlannedEnd: &to})
		if err != nil {
			t.Fatal(err)
		}
		if in < 0 {
			if _, err := st.CancelDowntimeEvent(ctx, d.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, p := range []string{plant, ""} {
		rows, err := st.ReliabilityByPlant(ctx, p, time.Now().AddDate(0, 0, -90))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range rows {
			if r.AssetTag == tag {
				found = true
				if r.FailureCount != 2 || r.AvailabilityPct > 100 {
					t.Fatalf("failures %d, availability %.1f", r.FailureCount, r.AvailabilityPct)
				}
			}
		}
		if !found {
			t.Fatalf("machine missing from reliability of %q", p)
		}
	}
}

func TestCancelledJobHandsItsFaultBack(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	report, err := st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Belt", MachineStopped: true}, "Op")
	if err != nil {
		t.Fatal(err)
	}
	state := func() (string, string) {
		t.Helper()
		r, err := st.getFaultReport(ctx, report.ID)
		if err != nil {
			t.Fatal(err)
		}
		wo, _ := r.Attrs["work_order"].(string)
		return r.Status, wo
	}
	first, _, err := st.ConvertFaultReport(ctx, report.ID, FaultReportConvert{}, "Sup")
	if err != nil {
		t.Fatal(err)
	}
	setStatus(t, st, ctx, first.Num, "cancelled")
	if status, wo := state(); status != "ack" || wo != "" {
		t.Fatalf("after cancel: %s, job %q", status, wo)
	}
	if err := st.DeleteFaultReport(ctx, report.ID.String()); !errors.Is(err, ErrConflict) {
		t.Fatalf("deleted a report that had a job: %v", err)
	}
	// Reopening takes it back.
	setStatus(t, st, ctx, first.Num, "open")
	if status, wo := state(); status != "investigating" || wo != first.Num {
		t.Fatalf("after reopening: %s, job %q", status, wo)
	}
	setStatus(t, st, ctx, first.Num, "cancelled")

	second, _, err := st.ConvertFaultReport(ctx, report.ID, FaultReportConvert{}, "Sup")
	if err != nil || second.Num == first.Num {
		t.Fatalf("raised again: %v, %v", second, err)
	}
	// The first job, reopened and finished, does not close the second's report.
	setStatus(t, st, ctx, first.Num, "open")
	in := FailureInput{Problem: "Belt or chain failure", Cause: "Normal wear", Remedy: "Replaced part"}
	for _, step := range []struct{ num, status, machine string }{
		{first.Num, "investigating", "down"}, {second.Num, "resolved", "idle"},
	} {
		if _, err := st.SetFailure(ctx, step.num, in, "Tech"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.CompleteWorkOrder(ctx, step.num); err != nil {
			t.Fatal(err)
		}
		if status, wo := state(); status != step.status || wo != second.Num || machineStatus(t, st, ctx, tag) != step.machine {
			t.Fatalf("after %s: report %s, job %s, machine %s", step.num, status, wo, machineStatus(t, st, ctx, tag))
		}
	}
}

func TestRaisingTheEstimateAsksForApproval(t *testing.T) {
	st, ctx := phase2Store(t)
	plant, tag := machine(t, st, ctx)
	edit := func(num string, estimate any, status string) (*WorkOrder, error) {
		p := WorkOrderPatch{Attrs: map[string]any{"estimatedCost": estimate}, EditedBy: "Planner"}
		if status != "" {
			p.Status = &status
		}
		return st.PatchWorkOrder(ctx, num, p)
	}
	old := newJob(t, st, ctx, tag, map[string]any{"estimatedCost": "900"})
	if _, err := st.pool.Exec(ctx, `UPDATE mes_plants SET attrs = attrs || '{"approval_threshold": 500}' WHERE code = $1`, plant); err != nil {
		t.Fatal(err)
	}
	// Saved again unchanged, from before the factory had a threshold.
	if wo, err := edit(old, "900", ""); err != nil || approvalState(wo.Attrs) != "" {
		t.Fatalf("unchanged estimate: %v %v", wo, err)
	}

	num := newJob(t, st, ctx, tag, map[string]any{"estimatedCost": "100", "raised_by": "Raiser"})
	setStatus(t, st, ctx, num, "in_progress")
	if wo, err := edit(num, "400", ""); err != nil || wo.ApprovalRequested || wo.Status != "in_progress" {
		t.Fatalf("below the threshold: %+v %v", wo, err)
	}
	if _, err := edit(num, "800", "completed"); !errors.Is(err, ErrConflict) {
		t.Fatalf("raised while completing: %v", err)
	}
	wo, err := edit(num, "800", "")
	if err != nil || !wo.ApprovalRequested || wo.Status != "open" || approvalState(wo.Attrs) != "pending" {
		t.Fatalf("over the threshold: %+v %v", wo, err)
	}
	for _, who := range []string{"Raiser", "Planner"} {
		if _, err := st.DecideApproval(ctx, num, true, "", who); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s approved it: %v", who, err)
		}
	}
	// Raised again while waiting: a decision made on the old figure is refused.
	if again, err := edit(num, "900", ""); err != nil || again.ApprovalRequested {
		t.Fatalf("raised while waiting: %+v %v", again, err)
	}
	if _, err := st.ApplyApprovalDecision(ctx, wo, true, "", "Boss"); !errors.Is(err, ErrConflict) {
		t.Fatalf("approved a stale estimate: %v", err)
	}
	if _, err := st.DecideApproval(ctx, num, true, "", "Boss"); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		estimate string
		state    string
	}{{"300", "approved"}, {"900", "approved"}, {"901", "pending"}} {
		wo, err := edit(num, step.estimate, "")
		if err != nil || approvalState(wo.Attrs) != step.state {
			t.Fatalf("approved 900, now %s: %v %v", step.estimate, wo.Attrs["approval"], err)
		}
	}
}

func TestDueDateIsCleared(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	num := newJob(t, st, ctx, tag, nil)
	due := time.Now().UTC()
	for _, c := range []struct {
		patch WorkOrderPatch
		set   bool
	}{{WorkOrderPatch{DueAt: &due}, true}, {WorkOrderPatch{}, true}, {WorkOrderPatch{ClearDueAt: true}, false}} {
		wo, err := st.PatchWorkOrder(ctx, num, c.patch)
		if err != nil || (wo.DueAt != nil) != c.set {
			t.Fatalf("%+v: due %v, %v", c.patch, wo.DueAt, err)
		}
	}
}
