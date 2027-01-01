package store

import (
	"errors"
	"testing"
	"time"
)

func TestARepairCarriesItsPlanAndMeetsTheCostLimit(t *testing.T) {
	st, ctx := phase2Store(t)
	plant, tag := machine(t, st, ctx)
	limit := 500000.0
	if _, err := st.UpdatePlant(ctx, plant, PlantPatch{ApprovalThreshold: &limit}); err != nil {
		t.Fatal(err)
	}
	photo := map[string]any{"id": "ph-1", "name": "belt.jpg"}
	report := func() *Alert {
		t.Helper()
		r, err := st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Belt", Description: "Squeals", Attachments: []any{photo}}, "Op")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	due := time.Now().Add(48 * time.Hour)
	wo, _, err := st.ConvertFaultReport(ctx, report().ID, FaultReportConvert{
		Title: "Change the belt", WOType: "corrective", DueAt: &due,
		Attrs: map[string]any{
			"description": "Use the spare in store 2", "estimatedCost": 600000.0, "partsRequired": "Belt B52",
			"reported_by": "Someone else", "attachments": []any{photo, map[string]any{"id": "ph-2"}},
		},
	}, "Sup")
	if err != nil {
		t.Fatal(err)
	}
	if wo.WOType != "corrective" || wo.Title != "Change the belt" || wo.Attrs["description"] != "Use the spare in store 2" || wo.Attrs["partsRequired"] != "Belt B52" {
		t.Fatalf("plan lost: %+v", wo)
	}
	if wo.Attrs["reported_by"] != "Op" || wo.Attrs["raised_by"] != "Sup" {
		t.Fatalf("who reported or decided can be written over: %+v", wo.Attrs)
	}
	if files, _ := wo.Attrs["attachments"].([]any); len(files) != 2 {
		t.Fatalf("photos: %v", wo.Attrs["attachments"])
	}
	if approvalState(wo.Attrs) != "pending" {
		t.Fatalf("over the limit but not waiting: %+v", wo.Attrs["approval"])
	}
	// The person who reported it sees who has the job.
	listed, err := st.ListFaultReports(ctx, "", 500)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range listed {
		if r.Attrs["work_order"] == wo.Num {
			job, _ := r.Attrs["job"].(map[string]any)
			found = job["status"] == "open" && job["approval"] == "pending" && job["due_at"] != nil
		}
	}
	if !found {
		t.Fatal("the report does not carry its job")
	}

	plain, _, err := st.ConvertFaultReport(ctx, report().ID, FaultReportConvert{Attrs: map[string]any{"estimatedCost": "400000"}}, "Sup")
	if err != nil || approvalState(plain.Attrs) != "" || plain.WOType != "breakdown" || plain.Attrs["description"] != "Squeals" {
		t.Fatalf("under the limit: %+v, %v", plain, err)
	}
	for _, in := range []FaultReportConvert{
		{WOType: "installation"},
		{Attrs: map[string]any{"approval": map[string]any{"state": "approved"}}},
		{Attrs: map[string]any{"estimatedCost": -1.0}},
	} {
		if _, _, err := st.ConvertFaultReport(ctx, report().ID, in, "Sup"); !errors.Is(err, ErrBadInput) {
			t.Fatalf("%+v: %v", in, err)
		}
	}
}

func TestAReportJoinsAnOpenJob(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)
	_, elsewhere := machine(t, st, ctx)
	report := func(tag string, stopped bool) *Alert {
		t.Helper()
		r, err := st.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Belt", MachineStopped: stopped, Attachments: []any{map[string]any{"id": "ph-" + tag + time.Now().String()}}}, "Op")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	job, _, err := st.ConvertFaultReport(ctx, report(tag, false).ID, FaultReportConvert{WOType: "corrective", Priority: "low"}, "Sup")
	if err != nil {
		t.Fatal(err)
	}
	second := report(tag, true)
	joined, a, err := st.ConvertFaultReport(ctx, second.ID, FaultReportConvert{WorkOrder: job.Num}, "Sup")
	if err != nil {
		t.Fatal(err)
	}
	if joined.Num != job.Num || joined.Priority != "low" || a.Status != "investigating" || a.Attrs["work_order"] != job.Num {
		t.Fatalf("joined: %+v %+v", joined, a)
	}
	if files, _ := joined.Attrs["attachments"].([]any); len(files) != 2 {
		t.Fatalf("photos: %v", joined.Attrs["attachments"])
	}
	if _, _, err := st.ConvertFaultReport(ctx, report(elsewhere, false).ID, FaultReportConvert{WorkOrder: job.Num}, "Sup"); !errors.Is(err, ErrBadInput) {
		t.Fatalf("another machine's job: %v", err)
	}
	if _, _, err := st.ConvertFaultReport(ctx, report(tag, false).ID, FaultReportConvert{WorkOrder: "WO-none"}, "Sup"); !errors.Is(err, ErrBadInput) {
		t.Fatalf("no such job: %v", err)
	}
	// Finishing the job closes both reports and ends the stop.
	if _, err := st.SetFailure(ctx, job.Num, FailureInput{Problem: "bearing failure", Cause: "Lack of lubrication", Remedy: "Replaced part"}, "Tech"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CompleteWorkOrder(ctx, job.Num); err != nil {
		t.Fatal(err)
	}
	done, err := st.getFaultReport(ctx, second.ID)
	if err != nil || done.Status != "resolved" || machineStatus(t, st, ctx, tag) == "down" {
		t.Fatalf("second report %+v, machine %s, %v", done, machineStatus(t, st, ctx, tag), err)
	}
	if _, _, err := st.ConvertFaultReport(ctx, report(tag, false).ID, FaultReportConvert{WorkOrder: job.Num}, "Sup"); !errors.Is(err, ErrConflict) {
		t.Fatalf("finished job: %v", err)
	}
}
