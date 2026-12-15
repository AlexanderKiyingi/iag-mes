package store

import (
	"regexp"
	"testing"
	"time"

	"github.com/google/uuid"
)

var (
	frNum = regexp.MustCompile(`^FR-\d{4,}$`)
	pmNum = regexp.MustCompile(`^PM-\d{4,}$`)
)

// Requests and PM schedules carry a readable number from the moment they are
// made, so nothing has to show or link by the UUID.
func TestFaultReportsAreNumbered(t *testing.T) {
	s, ctx := assetDeletePool(t)
	tag := newMachine(t, s, ctx)

	a, err := s.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Belt squeals"}, "op")
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	b, err := s.CreateFaultReport(ctx, FaultReportInput{AssetTag: tag, Title: "Oil on the floor"}, "op")
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	na, _ := a.Attrs["num"].(string)
	nb, _ := b.Attrs["num"].(string)
	if !frNum.MatchString(na) || !frNum.MatchString(nb) {
		t.Fatalf("numbers %q, %q: want FR-0001 style", na, nb)
	}
	if na == nb {
		t.Fatalf("two reports share %s", na)
	}

	list, err := s.ListFaultReports(ctx, "", 500)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, r := range list {
		if r.ID == a.ID {
			if got, _ := r.Attrs["num"].(string); got != na {
				t.Fatalf("listed as %q, created as %q", got, na)
			}
			return
		}
	}
	t.Fatalf("created report not listed")
}

func TestPMSchedulesAreNumbered(t *testing.T) {
	s, ctx := assetDeletePool(t)
	tag := newMachine(t, s, ctx)
	tpl, err := s.CreatePMTemplate(ctx, PMTemplate{Code: "TPL-" + uuid.NewString()[:8], Name: "Lube", IntervalDays: 30})
	if err != nil {
		t.Fatalf("template: %v", err)
	}
	sch, err := s.CreatePMSchedule(ctx, PMSchedule{TemplateID: tpl.ID, AssetTag: tag, NextDueAt: time.Now().Add(72 * time.Hour), Status: "scheduled"})
	if err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if !pmNum.MatchString(sch.Num) {
		t.Fatalf("created as %q: want PM-0001 style", sch.Num)
	}
	got, err := s.pmScheduleByID(ctx, sch.ID)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got.Num != sch.Num {
		t.Fatalf("read back as %q, created as %q", got.Num, sch.Num)
	}
	listed, err := s.ListPMSchedules(ctx, tag)
	if err != nil || len(listed) != 1 || listed[0].Num != sch.Num {
		t.Fatalf("listed %+v (%v), want %s", listed, err, sch.Num)
	}
}
