package jobs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"iag-mes/backend/internal/store"
)

// pmSyncLockKey is the advisory-lock key for the preventive-maintenance sync.
// Arbitrary but fixed; "MESPMSYN" as bytes.
const pmSyncLockKey int64 = 0x4d4553504d53594e

// SyncPreventiveMaintenance marks overdue preventive maintenance schedules and
// auto-generates work orders.
//
// It holds an advisory lock while it runs. The API server runs it on a loop,
// mes-jobs may too, and so can the admin route; the open-work-order check and
// the insert below are not atomic, so two concurrent runs could each raise a
// work order for the same schedule. A run that finds the lock taken does
// nothing — the holder is already doing the same work.
func SyncPreventiveMaintenance(ctx context.Context, st *store.Store) (created int, overdue int, err error) {
	_, err = st.WithAdvisoryLock(ctx, pmSyncLockKey, func() error {
		var e error
		created, overdue, e = syncPreventiveMaintenance(ctx, st)
		return e
	})
	return created, overdue, err
}

func syncPreventiveMaintenance(ctx context.Context, st *store.Store) (created int, overdue int, err error) {
	// Services a bigger one takes in wait for its job instead of raising theirs.
	together, err := st.ServicesDoneTogether(ctx)
	if err != nil {
		return 0, 0, err
	}
	late, err := st.SyncPMScheduleStatuses(ctx, together)
	if err != nil {
		return 0, 0, err
	}
	overdue = len(late)
	// Once, when it becomes late: its job is usually raised the day before, so
	// telling people only when a job was raised late told them almost never.
	for _, sch := range late {
		noticeOverdue(ctx, st, sch)
	}
	schedules, err := st.ListPMSchedules(ctx, "")
	if err != nil {
		return 0, overdue, err
	}
	retired, err := st.RetiredMachines(ctx)
	if err != nil {
		return 0, overdue, err
	}
	schedules = slices.DeleteFunc(schedules, func(sch store.PMSchedule) bool { return retired[sch.AssetTag] || sch.PausedAt != nil })
	now := time.Now().UTC()
	for _, sch := range schedules {
		// No date: due by running hours alone, below.
		if sch.NextDueAt.IsZero() || (sch.NextDueAt.After(now.Add(24*time.Hour)) && sch.Status != "overdue") {
			continue
		}
		if _, ok := together[sch.ID]; ok {
			continue
		}
		open, err := st.HasOpenWorkOrderForPMSchedule(ctx, sch.ID)
		if err != nil || open {
			continue
		}
		tpl, err := st.GetPMTemplate(ctx, sch.TemplateID)
		if err != nil {
			continue
		}
		if _, err := st.CreateWorkOrderFromPM(ctx, sch, *tpl); err != nil {
			continue
		}
		created++
	}
	// Running hours: a template with interval_hours is due by use as well as
	// by date, whichever comes first. A work order is raised at 90 % of the
	// interval — the date check's 24 h lead, in hours — and the schedule is
	// flagged overdue once the interval has run out.
	meters, err := st.ListMeterStatus(ctx)
	if err != nil {
		return created, overdue, err
	}
	byID := map[string]store.PMSchedule{}
	for _, sch := range schedules {
		byID[sch.ID.String()] = sch
	}
	for _, m := range meters {
		if m.State != "due" && m.State != "due_soon" {
			continue
		}
		sch, ok := byID[m.ScheduleID.String()]
		if !ok {
			continue
		}
		with, ok := together[sch.ID]
		if ok && with.Waiting {
			continue
		}
		if m.State == "due" && sch.Status == "scheduled" {
			if err := st.MarkScheduleOverdue(ctx, sch.ID); err == nil {
				overdue++
				_, _ = st.CreateAlert(ctx, store.Alert{
					Severity:   "warn",
					Source:     sch.AssetTag,
					Message:    fmt.Sprintf("Preventive maintenance due by running hours for %s (%.0f of %.0f h)", sch.AssetTag, deref(m.UsedHours), m.IntervalHours),
					OccurredAt: now,
				})
				st.Notify(ctx, store.Notice{
					Audience: store.AudiencePMOverdue,
					Title:    "PM due by running hours on " + sch.AssetTag,
					Message:  fmt.Sprintf("%.0f of %.0f h run since the last service.", deref(m.UsedHours), m.IntervalHours),
					Key:      sch.AssetTag,
				})
			}
		}
		open, err := st.HasOpenWorkOrderForPMSchedule(ctx, sch.ID)
		if err != nil || open {
			continue
		}
		tpl, err := st.GetPMTemplate(ctx, sch.TemplateID)
		if err != nil {
			continue
		}
		if _, err := st.CreateWorkOrderFromMeter(ctx, sch, *tpl, m); err != nil {
			continue
		}
		created++
	}
	return created, overdue, nil
}

func noticeOverdue(ctx context.Context, st *store.Store, sch store.PMSchedule) {
	msg := fmt.Sprintf("Preventive maintenance %s on %s was due %s and is not done.", sch.Num, sch.AssetTag, sch.NextDueAt.Format("2 January 2006"))
	_, _ = st.CreateAlert(ctx, store.Alert{Severity: "warn", Source: sch.AssetTag, Message: msg})
	st.Notify(ctx, store.Notice{Audience: store.AudiencePMOverdue, Title: "PM overdue on " + sch.AssetTag, Message: msg, Key: sch.AssetTag})
}

func deref(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}
