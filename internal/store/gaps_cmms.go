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

func (s *Store) CreateWorkOrderFromPM(ctx context.Context, sch PMSchedule, tpl PMTemplate) (*WorkOrder, error) {
	num, err := s.NextWorkOrderNum(ctx)
	if err != nil {
		return nil, err
	}
	due := sch.NextDueAt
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

func (s *Store) SyncPMScheduleStatuses(ctx context.Context) (overdue int, err error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE mes_pm_schedules SET status = 'overdue', updated_at = NOW()
		WHERE status = 'scheduled' AND next_due_at < NOW() AND paused_at IS NULL
		  AND asset_tag NOT IN (SELECT tag FROM mes_assets WHERE status = 'retired')`)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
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
