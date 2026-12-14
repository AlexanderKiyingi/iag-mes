package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDeleteFaultReportRemovesAnUntouchedReport(t *testing.T) {
	s, ctx := assetDeletePool(t)
	tag := newMachine(t, s, ctx)
	r, err := s.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Typed on the wrong machine"}, "op")
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if err := s.DeleteFaultReport(ctx, r.ID.String()); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.getFaultReport(ctx, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("report still readable: %v", err)
	}
	if err := s.DeleteFaultReport(ctx, r.ID.String()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: want not found, got %v", err)
	}
}

func TestDeleteFaultReportRefusesOnceActedOn(t *testing.T) {
	s, ctx := assetDeletePool(t)
	tag := newMachine(t, s, ctx)

	converted, _ := s.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Belt slipping"}, "op")
	wo, _, err := s.ConvertFaultReport(ctx, converted.ID, FaultReportConvert{}, "sup")
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	err = s.DeleteFaultReport(ctx, converted.ID.String())
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), wo.Num) {
		t.Fatalf("converted report: want a conflict naming %s, got %v", wo.Num, err)
	}

	rejected, _ := s.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Noise"}, "op")
	if _, err := s.RejectFaultReport(ctx, rejected.ID, "normal noise", "sup"); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if err := s.DeleteFaultReport(ctx, rejected.ID.String()); !errors.Is(err, ErrConflict) {
		t.Fatalf("rejected report: want conflict, got %v", err)
	}
}

// A "machine stopped" report opened a downtime event. The report stays until
// that stoppage is dealt with on its own.
func TestDeleteFaultReportWaitsForItsStoppage(t *testing.T) {
	s, ctx := assetDeletePool(t)
	tag := newMachine(t, s, ctx)
	r, err := s.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Stopped dead", MachineStopped: true}, "op")
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	dt, _ := r.Attrs["downtime_event_id"].(string)
	if dt == "" {
		t.Skip("this deployment does not open a stoppage for a stopped machine")
	}
	err = s.DeleteFaultReport(ctx, r.ID.String())
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "stoppage") {
		t.Fatalf("want a conflict naming the stoppage, got %v", err)
	}
	if err := s.DeleteDowntimeEvent(ctx, dt); err != nil {
		t.Fatalf("delete stoppage: %v", err)
	}
	if err := s.DeleteFaultReport(ctx, r.ID.String()); err != nil {
		t.Fatalf("delete after the stoppage went: %v", err)
	}
}

func TestDeleteFaultReportRejectsABadID(t *testing.T) {
	s, ctx := assetDeletePool(t)
	if err := s.DeleteFaultReport(ctx, "FR-1"); !errors.Is(err, ErrBadInput) {
		t.Fatalf("want bad input, got %v", err)
	}
	// Any other kind of alert is not a fault report, so it is not found here.
	a, err := s.CreateAlert(ctx, Alert{Severity: "warn", Source: "x", Message: "sensor"})
	if err != nil {
		t.Fatalf("alert: %v", err)
	}
	if err := s.DeleteFaultReport(ctx, a.ID.String()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("plain alert: want not found, got %v", err)
	}
}

func TestDeletePMTemplate(t *testing.T) {
	s, ctx := assetDeletePool(t)
	tag := newMachine(t, s, ctx)
	newTpl := func() *PMTemplate {
		tpl, err := s.CreatePMTemplate(ctx, PMTemplate{Code: "TPL-" + uuid.NewString()[:8], Name: "Lube", IntervalDays: 30})
		if err != nil {
			t.Fatalf("template: %v", err)
		}
		return tpl
	}

	unused := newTpl()
	if err := s.DeletePMTemplate(ctx, unused.ID.String()); err != nil {
		t.Fatalf("unused: %v", err)
	}
	if _, err := s.GetPMTemplate(ctx, unused.ID); err == nil {
		t.Fatal("template still readable after delete")
	}

	scheduled := newTpl()
	sch, err := s.CreatePMSchedule(ctx, PMSchedule{TemplateID: scheduled.ID, AssetTag: tag, NextDueAt: time.Now().Add(72 * time.Hour)})
	if err != nil {
		t.Fatalf("schedule: %v", err)
	}
	err = s.DeletePMTemplate(ctx, scheduled.ID.String())
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "1 schedule") {
		t.Fatalf("scheduled: want a conflict naming 1 schedule, got %v", err)
	}

	// A schedule that has run is held by its work orders, and says so.
	wo, err := s.CreateWorkOrderFromPM(ctx, *sch, *scheduled)
	if err != nil {
		t.Fatalf("work order: %v", err)
	}
	if err := s.DeletePMSchedule(ctx, sch.ID.String()); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "work orders") {
		t.Fatalf("schedule that ran: want a conflict naming work orders, got %v", err)
	}

	// With the schedule out of the way, the open job made from the template
	// still holds it; once the job is cancelled it does not.
	if _, err := s.Pool().Exec(ctx, `UPDATE mes_work_orders SET pm_schedule_id = NULL WHERE num = $1`, wo.Num); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if err := s.DeletePMSchedule(ctx, sch.ID.String()); err != nil {
		t.Fatalf("drop schedule: %v", err)
	}
	err = s.DeletePMTemplate(ctx, scheduled.ID.String())
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "1 open work order") {
		t.Fatalf("open job: want a conflict naming 1 open work order, got %v", err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE mes_work_orders SET status = 'cancelled' WHERE num = $1`, wo.Num); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := s.DeletePMTemplate(ctx, scheduled.ID.String()); err != nil {
		t.Fatalf("after the job was cancelled: %v", err)
	}

	if err := s.DeletePMTemplate(ctx, "TPL-ROAST-PM"); !errors.Is(err, ErrBadInput) {
		t.Fatalf("bad id: want bad input, got %v", err)
	}
}
