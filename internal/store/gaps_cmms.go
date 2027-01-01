package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type WorkOrderPatch struct {
	Title     *string        `json:"title"`
	Priority  *string        `json:"priority"`
	Status    *string        `json:"status"`
	Assignee  *string        `json:"assignee"`
	DueAt     *time.Time     `json:"due_at"`
	Checklist []any          `json:"checklist"`
	Attrs     map[string]any `json:"attrs"`
	// ClearDueAt takes the due date off; a missing due_at leaves it alone.
	ClearDueAt bool `json:"clear_due_at"`
	// EditedBy is who is making the change, for the approval rule.
	EditedBy string `json:"-"`
}

// NextWorkOrderNum hands out the next WO-<n> from mes_work_order_num_seq
// (migration 020). nextval() is atomic, so two work orders raised at the same
// moment get different numbers; MAX+1 used to give them the same one.
//
// A caller may also send its own num on POST /work-orders. If someone typed a
// number the sequence has not reached yet, skip it rather than hand it out a
// second time and fail on UNIQUE(num).
func (s *Store) NextWorkOrderNum(ctx context.Context) (string, error) {
	for range 1000 {
		var num string
		var taken bool
		err := s.pool.QueryRow(ctx, `
			SELECT n, EXISTS(SELECT 1 FROM mes_work_orders WHERE num = n)
			FROM (SELECT 'WO-' || nextval('mes_work_order_num_seq')::text AS n) x`).Scan(&num, &taken)
		if err != nil {
			return "", err
		}
		if !taken {
			return num, nil
		}
	}
	return "", fmt.Errorf("no free work-order number after 1000 tries")
}

func (s *Store) StartWorkOrder(ctx context.Context, num string) (*WorkOrder, error) {
	status := "in_progress"
	return s.PatchWorkOrder(ctx, num, WorkOrderPatch{Status: &status})
}

// CreateWorkOrderFromPM raises a schedule's job, due when the schedule is.
func (s *Store) CreateWorkOrderFromPM(ctx context.Context, sch PMSchedule, tpl PMTemplate) (*WorkOrder, error) {
	return s.createWorkOrderFromPM(ctx, sch, tpl, sch.NextDueAt)
}

// CreateWorkOrderFromMeter raises the job of a service due by running hours.
// The calendar date can be months away, so the job is due when the hours run
// out at the machine's recent rate: now if they have, or if no rate is known.
func (s *Store) CreateWorkOrderFromMeter(ctx context.Context, sch PMSchedule, tpl PMTemplate, m MeterStatus) (*WorkOrder, error) {
	now := time.Now().UTC()
	due := now
	if m.State == "due_soon" && m.UsedHours != nil {
		rate, ok, err := s.meterRate(ctx, sch.AssetTag, now)
		if err != nil {
			return nil, err
		}
		if ok {
			due = now.Add(time.Duration((m.IntervalHours - *m.UsedHours) / rate * 24 * float64(time.Hour)))
		}
	}
	if sch.NextDueAt.Before(due) {
		due = sch.NextDueAt
	}
	return s.createWorkOrderFromPM(ctx, sch, tpl, due)
}

func (s *Store) createWorkOrderFromPM(ctx context.Context, sch PMSchedule, tpl PMTemplate, due time.Time) (*WorkOrder, error) {
	num, err := s.NextWorkOrderNum(ctx)
	if err != nil {
		return nil, err
	}
	attrs := map[string]any{
		"checklist":     tpl.Checklist,
		"pm_template":   tpl.Code,
		"auto_generated": true,
	}
	// The template's parts are the job's planned parts (planned_parts.go).
	if parts := TemplateParts(tpl); len(parts) > 0 {
		attrs["parts_planned"] = parts
		attrs["partsRequired"] = partsLine(parts)
	}
	wo := WorkOrder{
		Num:      num,
		Title:    fmt.Sprintf("%s — %s", tpl.Name, sch.AssetTag),
		AssetTag: sch.AssetTag,
		WOType:   "preventive",
		Priority: "medium",
		Status:   "open",
		DueAt:    &due,
		Attrs:    attrs,
	}
	var attrsJSON []byte
	attrsJSON, _ = json.Marshal(attrs)
	var pmScheduleID = sch.ID
	err = s.pool.QueryRow(ctx, `
		INSERT INTO mes_work_orders (num, title, asset_tag, wo_type, priority, status, due_at, attrs, pm_schedule_id)
		VALUES ($1,$2,$3,'preventive','medium','open',$4,$5::jsonb,$6)
		RETURNING id, num, title, asset_tag, wo_type, priority, status, assignee, due_at, completed_at, attrs, created_at, updated_at`,
		wo.Num, wo.Title, wo.AssetTag, wo.DueAt, attrsJSON, pmScheduleID).Scan(
		&wo.ID, &wo.Num, &wo.Title, &wo.AssetTag, &wo.WOType, &wo.Priority, &wo.Status,
		&wo.Assignee, &wo.DueAt, &wo.CompletedAt, &attrsJSON, &wo.CreatedAt, &wo.UpdatedAt)
	if err != nil {
		return nil, err
	}
	wo.Attrs = scanAttrs(attrsJSON)
	return &wo, nil
}

func (s *Store) HasOpenWorkOrderForPMSchedule(ctx context.Context, scheduleID uuid.UUID) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM mes_work_orders
			WHERE pm_schedule_id = $1 AND status NOT IN ('completed', 'cancelled')
		)`, scheduleID).Scan(&exists)
	return exists, err
}

func (s *Store) CreatePMTemplate(ctx context.Context, t PMTemplate) (*PMTemplate, error) {
	if t.Attrs != nil {
		if err := NormalizeTemplateParts(t.Attrs); err != nil {
			return nil, err
		}
	}
	checklist, _ := json.Marshal(t.Checklist)
	attrs, _ := json.Marshal(t.Attrs)
	err := s.pool.QueryRow(ctx, `
		INSERT INTO mes_pm_templates (code, name, asset_category, checklist, interval_days, attrs)
		VALUES ($1,$2,$3,COALESCE($4::jsonb,'[]'),COALESCE(NULLIF($5,0),30),COALESCE($6::jsonb,'{}'))
		RETURNING id, code, name, asset_category, checklist, interval_days, attrs`,
		t.Code, t.Name, t.AssetCategory, checklist, t.IntervalDays, attrs).Scan(
		&t.ID, &t.Code, &t.Name, &t.AssetCategory, &checklist, &t.IntervalDays, &attrs)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(checklist, &t.Checklist)
	t.Attrs = scanAttrs(attrs)
	return &t, nil
}

func (s *Store) CreatePMSchedule(ctx context.Context, sch PMSchedule) (*PMSchedule, error) {
	return scanPMSchedule(s.pool.QueryRow(ctx, `
		INSERT INTO mes_pm_schedules (template_id, asset_tag, next_due_at, status)
		VALUES ($1,$2,$3,COALESCE(NULLIF($4,''),'scheduled'))
		RETURNING `+pmScheduleColumns,
		sch.TemplateID, sch.AssetTag, sch.NextDueAt, sch.Status))
}

// SyncPMScheduleStatuses marks schedules overdue once their due day has ended
// at the machine's factory, and returns the ones it marked. A service due this
// morning is not late until tomorrow.
func (s *Store) SyncPMScheduleStatuses(ctx context.Context) ([]PMSchedule, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE mes_pm_schedules SET status = 'overdue', updated_at = NOW()
		WHERE id IN (
			SELECT sch.id FROM mes_pm_schedules sch
			LEFT JOIN mes_assets a ON a.tag = sch.asset_tag
			LEFT JOIN mes_sections sec ON sec.id = a.section_id
			LEFT JOIN mes_plants p ON p.id = sec.plant_id
			LEFT JOIN pg_timezone_names z ON z.name = p.timezone
			WHERE sch.status = 'scheduled' AND sch.paused_at IS NULL AND sch.next_due_at < NOW()
			  AND a.status IS DISTINCT FROM 'retired'
			  AND (sch.next_due_at AT TIME ZONE COALESCE(z.name, 'UTC'))::date
			    < (NOW() AT TIME ZONE COALESCE(z.name, 'UTC'))::date)
		RETURNING `+pmScheduleColumns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PMSchedule
	for rows.Next() {
		sch, err := scanPMSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sch)
	}
	return out, rows.Err()
}

func (s *Store) GetPMTemplate(ctx context.Context, id uuid.UUID) (*PMTemplate, error) {
	var t PMTemplate
	var checklist, attrs []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, code, name, asset_category, checklist, interval_days, attrs
		FROM mes_pm_templates WHERE id = $1`, id).Scan(
		&t.ID, &t.Code, &t.Name, &t.AssetCategory, &checklist, &t.IntervalDays, &attrs)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal(checklist, &t.Checklist)
	t.Attrs = scanAttrs(attrs)
	return &t, nil
}

// advanceSchedule records a service as done and sets the next one. skipped says
// its date was already moved on when the job was cancelled, before it was
// reopened and done after all.
func advanceSchedule(ctx context.Context, tx pgx.Tx, scheduleID uuid.UUID, skipped bool) error {
	var due time.Time
	var intervalDays int
	var fixed bool
	err := tx.QueryRow(ctx, `
		SELECT s.next_due_at, t.interval_days, COALESCE((t.attrs->>'fixed_dates')::boolean, false)
		FROM mes_pm_schedules s
		JOIN mes_pm_templates t ON t.id = s.template_id
		WHERE s.id = $1 FOR UPDATE OF s`, scheduleID).Scan(&due, &intervalDays, &fixed)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	next := nextDueAfter(due, intervalDays, fixed, now)
	if fixed && skipped && due.After(now) {
		next = due
	}
	_, err = tx.Exec(ctx, `
		UPDATE mes_pm_schedules SET last_done_at=$2, next_due_at=$3, status='scheduled', updated_at=NOW()
		WHERE id=$1`, scheduleID, now, next)
	return err
}

// nextDueAfter is a schedule's next due date once a job is done at `done`.
// By default it is counted from the day the job was done, so a late job
// pushes every later one back. A template with fixed_dates keeps its
// calendar: the next date is the old one plus whole intervals, the first
// still ahead — what an annual plan needs to stay true.
func nextDueAfter(prevDue time.Time, intervalDays int, fixed bool, done time.Time) time.Time {
	if intervalDays <= 0 {
		intervalDays = 30
	}
	if !fixed {
		return done.AddDate(0, 0, intervalDays)
	}
	next := prevDue.AddDate(0, 0, intervalDays)
	for !next.After(done) {
		next = next.AddDate(0, 0, intervalDays)
	}
	return next
}
