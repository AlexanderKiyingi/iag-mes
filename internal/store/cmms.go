package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-mes/backend/internal/events"
)

type WorkOrder struct {
	ID          uuid.UUID      `json:"id"`
	Num         string         `json:"num"`
	Title       string         `json:"title"`
	AssetTag    string         `json:"asset_tag"`
	WOType      string         `json:"wo_type"`
	Priority    string         `json:"priority"`
	Status      string         `json:"status"`
	Assignee    *string        `json:"assignee,omitempty"`
	DueAt       *time.Time     `json:"due_at,omitempty"`
	CompletedAt *time.Time     `json:"completed_at,omitempty"`
	Attrs       map[string]any `json:"attrs"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

type DowntimeEvent struct {
	ID       uuid.UUID `json:"id"`
	AssetTag string    `json:"asset_tag"`
	Category string    `json:"category"`
	Reason   string    `json:"reason"`
	// scheduled | open | closed | cancelled (013). A scheduled row is a stop
	// agreed before it happens; it says nothing about the machine right now.
	State        string         `json:"state"`
	StartedAt    time.Time      `json:"started_at"`
	EndedAt      *time.Time     `json:"ended_at,omitempty"`
	PlannedStart *time.Time     `json:"planned_start,omitempty"`
	PlannedEnd   *time.Time     `json:"planned_end,omitempty"`
	KgLost       *float64       `json:"kg_lost,omitempty"`
	OperatorRef  *string        `json:"operator_ref,omitempty"`
	Attrs        map[string]any `json:"attrs"`
	CreatedAt    time.Time      `json:"created_at"`
}

// DowntimeStates are the only values mes_downtime_events.state accepts (013).
var DowntimeStates = []string{"scheduled", "open", "closed", "cancelled"}

// Every downtime read selects these, in this order, so one scan helper serves
// them all.
const downtimeColumns = `id, asset_tag, category, reason, state, started_at, ended_at,
	      planned_start, planned_end, kg_lost, operator_ref, attrs, created_at`

type PMTemplate struct {
	ID            uuid.UUID      `json:"id"`
	Code          string         `json:"code"`
	Name          string         `json:"name"`
	AssetCategory string         `json:"asset_category"`
	Checklist     []any          `json:"checklist"`
	IntervalDays  int            `json:"interval_days"`
	Attrs         map[string]any `json:"attrs"`
}

type PMSchedule struct {
	ID uuid.UUID `json:"id"`
	// Num is the readable number (PM-0001) people use instead of the id.
	Num        string     `json:"num"`
	TemplateID uuid.UUID  `json:"template_id"`
	AssetTag   string     `json:"asset_tag"`
	NextDueAt  time.Time  `json:"next_due_at"`
	LastDoneAt *time.Time `json:"last_done_at,omitempty"`
	Status     string     `json:"status"`
}

func (s *Store) ListWorkOrders(ctx context.Context, status string, limit int) ([]WorkOrder, error) {
	return s.ListWorkOrdersOfType(ctx, status, "", limit)
}

// IsProductionWorkOrderType reports a wo_type the Production app used for its
// batch records. Work orders belong to maintenance, so no new one is accepted.
func IsProductionWorkOrderType(woType string) bool {
	return strings.EqualFold(strings.TrimSpace(woType), "production")
}

// ListWorkOrdersOfType is ListWorkOrders narrowed to one wo_type (case
// ignored) when woType is set. The Production app reads its old batch
// records this way instead of pulling every maintenance job.
func (s *Store) ListWorkOrdersOfType(ctx context.Context, status, woType string, limit int) ([]WorkOrder, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT id, num, title, asset_tag, wo_type, priority, status, assignee, due_at, completed_at, attrs, created_at, updated_at
	      FROM mes_work_orders WHERE 1=1`
	args := []any{}
	if status != "" {
		args = append(args, status)
		q += fmt.Sprintf(` AND status = $%d`, len(args))
	}
	if woType != "" {
		args = append(args, woType)
		q += fmt.Sprintf(` AND lower(wo_type) = lower($%d)`, len(args))
	}
	q += fmt.Sprintf(` ORDER BY due_at NULLS LAST, created_at DESC LIMIT %d`, limit)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkOrders(rows)
}

func (s *Store) GetWorkOrder(ctx context.Context, num string) (*WorkOrder, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, num, title, asset_tag, wo_type, priority, status, assignee, due_at, completed_at, attrs, created_at, updated_at
		FROM mes_work_orders WHERE num = $1`, num)
	return scanWorkOrderRow(row)
}

func (s *Store) CreateWorkOrder(ctx context.Context, wo WorkOrder) (*WorkOrder, error) {
	var attrs []byte
	if wo.Attrs != nil {
		attrs, _ = json.Marshal(wo.Attrs)
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO mes_work_orders (num, title, asset_tag, wo_type, priority, status, assignee, due_at, attrs)
		VALUES ($1,$2,$3,COALESCE(NULLIF($4,''),'preventive'),COALESCE(NULLIF($5,''),'medium'),
		        COALESCE(NULLIF($6,''),'open'),$7,$8,COALESCE($9::jsonb,'{}'))
		RETURNING id, num, title, asset_tag, wo_type, priority, status, assignee, due_at, completed_at, attrs, created_at, updated_at`,
		wo.Num, wo.Title, wo.AssetTag, wo.WOType, wo.Priority, wo.Status, wo.Assignee, wo.DueAt, attrs).Scan(
		&wo.ID, &wo.Num, &wo.Title, &wo.AssetTag, &wo.WOType, &wo.Priority, &wo.Status,
		&wo.Assignee, &wo.DueAt, &wo.CompletedAt, &attrs, &wo.CreatedAt, &wo.UpdatedAt)
	if err != nil {
		// A num the caller chose that is already in use: say so (409), not 500.
		if _, ok := IsUniqueViolation(err); ok {
			return nil, fmt.Errorf("%w: work order %s already exists", ErrConflict, wo.Num)
		}
		return nil, err
	}
	wo.Attrs = scanAttrs(attrs)
	s.NotifyAssigned(ctx, &wo)
	return &wo, nil
}

func (s *Store) CompleteWorkOrder(ctx context.Context, num string) (*WorkOrder, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	wo, err := s.getWorkOrderTx(ctx, tx, num)
	if err != nil {
		return nil, err
	}
	// Approval, checklist, sign-off and failure code (maintenance_phase2.go).
	if err := CheckCompletion(wo); err != nil {
		return nil, err
	}
	var pmScheduleID *uuid.UUID
	_ = tx.QueryRow(ctx, `SELECT pm_schedule_id FROM mes_work_orders WHERE num=$1`, num).Scan(&pmScheduleID)
	now := time.Now().UTC()
	_, err = tx.Exec(ctx, `UPDATE mes_work_orders SET status='completed', completed_at=$2, updated_at=NOW() WHERE num=$1`, num, now)
	if err != nil {
		return nil, err
	}
	wo.Status = "completed"
	wo.CompletedAt = &now
	if s.bus != nil {
		data := map[string]any{
			"work_order_num": num,
			"asset_tag":      wo.AssetTag,
			"timestamp":      now.Format(time.RFC3339),
		}
		if err := s.bus.PublishTx(ctx, tx, events.TypeWorkOrderDone, data, wo.AssetTag); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if pmScheduleID != nil {
		_ = s.AdvancePMScheduleAfterComplete(ctx, *pmScheduleID)
	}
	// A job raised from a fault report closes the report and its stop.
	s.completeFaultReport(ctx, wo)
	// Installation raises commissioning; commissioning puts the machine in
	// service (installation.go).
	s.afterInstallationWork(ctx, wo)
	return wo, nil
}

func (s *Store) getWorkOrderTx(ctx context.Context, tx pgx.Tx, num string) (*WorkOrder, error) {
	row := tx.QueryRow(ctx, `
		SELECT id, num, title, asset_tag, wo_type, priority, status, assignee, due_at, completed_at, attrs, created_at, updated_at
		FROM mes_work_orders WHERE num = $1`, num)
	return scanWorkOrderRow(row)
}

func (s *Store) ListDowntimeEvents(ctx context.Context, assetTag, state string, limit int) ([]DowntimeEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT ` + downtimeColumns + `
	      FROM mes_downtime_events WHERE 1=1`
	args := []any{}
	if assetTag != "" {
		args = append(args, assetTag)
		q += fmt.Sprintf(` AND asset_tag = $%d`, len(args))
	}
	// A planned stop is not part of the live downtime log — it has not
	// happened. Callers that want the planned board ask for it by state, which
	// is what keeps every client written before 013 seeing what it saw before.
	if state != "" {
		args = append(args, state)
		q += fmt.Sprintf(` AND state = $%d`, len(args))
	} else {
		q += ` AND state <> 'scheduled'`
	}
	q += fmt.Sprintf(` ORDER BY started_at DESC LIMIT %d`, limit)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DowntimeEvent
	for rows.Next() {
		var d DowntimeEvent
		var attrs []byte
		if err := rows.Scan(&d.ID, &d.AssetTag, &d.Category, &d.Reason, &d.State, &d.StartedAt, &d.EndedAt,
			&d.PlannedStart, &d.PlannedEnd, &d.KgLost, &d.OperatorRef, &attrs, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.Attrs = scanAttrs(attrs)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) CreateDowntimeEvent(ctx context.Context, d DowntimeEvent) (*DowntimeEvent, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var attrs []byte
	if d.Attrs != nil {
		attrs, _ = json.Marshal(d.Attrs)
	}
	// ended_at is accepted here so a stoppage can be recorded after it is over.
	// Without it the only way to close an event was POST /:id/end, which stamps
	// NOW() — so yesterday's 45-minute outage became an open event whose
	// duration, once ended, was the time since someone typed it in. Every
	// client computing minutes from these two columns was reading a number
	// nobody could enter.
	// 013: a stop can now be written before it happens. 'scheduled' is the
	// only state a caller may create besides the default — an event cannot be
	// born closed or cancelled.
	if d.State == "" {
		d.State = "open"
	}
	if d.State != "open" && d.State != "scheduled" {
		return nil, fmt.Errorf("%w: state must be open or scheduled on create", ErrBadInput)
	}
	// The planned window is the agreed one; started_at carries it until the
	// stop actually begins, so the board and the log order on one column.
	if d.State == "scheduled" {
		if d.PlannedStart == nil {
			return nil, fmt.Errorf("%w: a scheduled stop needs a planned start", ErrBadInput)
		}
		if d.PlannedEnd != nil && !d.PlannedEnd.After(*d.PlannedStart) {
			return nil, fmt.Errorf("%w: the planned end must be after the planned start", ErrBadInput)
		}
		d.StartedAt = *d.PlannedStart
		d.EndedAt = nil
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO mes_downtime_events (asset_tag, category, reason, state, started_at, ended_at,
		                                 planned_start, planned_end, kg_lost, operator_ref, attrs)
		VALUES ($1,$2,$3,$4,COALESCE($5,NOW()),$6,$7,$8,$9,NULLIF($10,''),COALESCE($11::jsonb,'{}'))
		RETURNING `+downtimeColumns,
		d.AssetTag, d.Category, d.Reason, d.State, d.StartedAt, d.EndedAt,
		d.PlannedStart, d.PlannedEnd, d.KgLost, d.OperatorRef, attrs).Scan(
		&d.ID, &d.AssetTag, &d.Category, &d.Reason, &d.State, &d.StartedAt, &d.EndedAt,
		&d.PlannedStart, &d.PlannedEnd, &d.KgLost, &d.OperatorRef, &attrs, &d.CreatedAt)
	if err != nil {
		return nil, err
	}
	d.Attrs = scanAttrs(attrs)
	// Only an open event means the machine is down now. A historical one is
	// being written up after the fact and says nothing about the present, so
	// marking the asset down would strand it there — nothing clears it except
	// ending an event that is already ended.
	// ...and a scheduled stop has not happened at all, so it must not take the
	// machine down now, nor raise the alert that says one just stopped.
	if d.EndedAt == nil && d.State == "open" {
		_, _ = tx.Exec(ctx, `UPDATE mes_assets SET status='down', updated_at=NOW() WHERE tag=$1`, d.AssetTag)
	}
	if s.bus != nil && d.State == "open" {
		data := map[string]any{
			"asset_tag": d.AssetTag,
			"category":  d.Category,
			"reason":    d.Reason,
			"timestamp": d.StartedAt.UTC().Format(time.RFC3339),
		}
		if err := s.bus.PublishTx(ctx, tx, events.TypeDowntimeStarted, data, d.AssetTag); err != nil {
			return nil, err
		}
		if recipient := events.DefaultNotifyRecipient(); recipient != "" {
			body := fmt.Sprintf("Asset %s reported downtime", d.AssetTag)
			if d.Reason != "" {
				body = fmt.Sprintf("Asset %s reported downtime: %s", d.AssetTag, d.Reason)
			}
			s.bus.PublishAlert(ctx, "", recipient, "mes.alert", map[string]string{
				"Title": "Machine downtime started",
				"Body":  body,
			}, d.AssetTag)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &d, nil
}

// StartDowntimeEvent turns a planned stop into one that is happening: the
// machine goes down now, the "downtime started" event fires now, and
// started_at becomes the real start. planned_start keeps the agreed time, so
// a stop that began late can still be seen to have begun late.
func (s *Store) StartDowntimeEvent(ctx context.Context, id uuid.UUID) (*DowntimeEvent, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var d DowntimeEvent
	var attrs []byte
	err = tx.QueryRow(ctx, `
		SELECT `+downtimeColumns+`
		FROM mes_downtime_events WHERE id = $1 FOR UPDATE`, id).Scan(
		&d.ID, &d.AssetTag, &d.Category, &d.Reason, &d.State, &d.StartedAt, &d.EndedAt,
		&d.PlannedStart, &d.PlannedEnd, &d.KgLost, &d.OperatorRef, &attrs, &d.CreatedAt)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if d.State != "scheduled" {
		return nil, fmt.Errorf("%w: only a scheduled stop can be started", ErrBadInput)
	}

	now := time.Now().UTC()
	if _, err := tx.Exec(ctx,
		`UPDATE mes_downtime_events SET state='open', started_at=$2 WHERE id=$1`, id, now); err != nil {
		return nil, err
	}
	_, _ = tx.Exec(ctx, `UPDATE mes_assets SET status='down', updated_at=NOW() WHERE tag=$1`, d.AssetTag)
	d.State, d.StartedAt = "open", now
	d.Attrs = scanAttrs(attrs)

	if s.bus != nil {
		data := map[string]any{
			"asset_tag": d.AssetTag,
			"category":  d.Category,
			"reason":    d.Reason,
			"timestamp": now.Format(time.RFC3339),
			"planned":   true,
		}
		if err := s.bus.PublishTx(ctx, tx, events.TypeDowntimeStarted, data, d.AssetTag); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &d, nil
}

// CancelDowntimeEvent drops a plan. Only a stop that has not begun can be
// cancelled — one that is already running is ended, not un-happened.
func (s *Store) CancelDowntimeEvent(ctx context.Context, id uuid.UUID) (*DowntimeEvent, error) {
	var d DowntimeEvent
	var attrs []byte
	err := s.pool.QueryRow(ctx, `
		UPDATE mes_downtime_events SET state='cancelled'
		 WHERE id = $1 AND state = 'scheduled'
		RETURNING `+downtimeColumns, id).Scan(
		&d.ID, &d.AssetTag, &d.Category, &d.Reason, &d.State, &d.StartedAt, &d.EndedAt,
		&d.PlannedStart, &d.PlannedEnd, &d.KgLost, &d.OperatorRef, &attrs, &d.CreatedAt)
	if err != nil {
		if err == pgx.ErrNoRows {
			// Either there is no such row, or it is not scheduled any more.
			var state string
			if e := s.pool.QueryRow(ctx,
				`SELECT state FROM mes_downtime_events WHERE id = $1`, id).Scan(&state); e != nil {
				return nil, ErrNotFound
			}
			return nil, fmt.Errorf("%w: a %s stop cannot be cancelled", ErrBadInput, state)
		}
		return nil, err
	}
	d.Attrs = scanAttrs(attrs)
	return &d, nil
}

func (s *Store) EndDowntimeEvent(ctx context.Context, id uuid.UUID) (*DowntimeEvent, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var d DowntimeEvent
	var attrs []byte
	err = tx.QueryRow(ctx, `
		SELECT `+downtimeColumns+`
		FROM mes_downtime_events WHERE id = $1 FOR UPDATE`, id).Scan(
		&d.ID, &d.AssetTag, &d.Category, &d.Reason, &d.State, &d.StartedAt, &d.EndedAt,
		&d.PlannedStart, &d.PlannedEnd, &d.KgLost, &d.OperatorRef, &attrs, &d.CreatedAt)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	now := time.Now().UTC()
	if d.State == "scheduled" {
		return nil, fmt.Errorf("%w: that stop has not started yet — start it first", ErrBadInput)
	}
	if d.State == "cancelled" {
		return nil, fmt.Errorf("%w: that stop was cancelled", ErrBadInput)
	}
	_, err = tx.Exec(ctx, `UPDATE mes_downtime_events SET ended_at=$2, state='closed' WHERE id=$1`, id, now)
	if err != nil {
		return nil, err
	}
	d.EndedAt = &now
	d.State = "closed"
	d.Attrs = scanAttrs(attrs)
	_, _ = tx.Exec(ctx, `UPDATE mes_assets SET status='idle', updated_at=NOW() WHERE tag=$1`, d.AssetTag)
	if s.bus != nil {
		data := map[string]any{
			"asset_tag": d.AssetTag,
			"timestamp": now.Format(time.RFC3339),
		}
		if err := s.bus.PublishTx(ctx, tx, events.TypeDowntimeEnded, data, d.AssetTag); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) ListPMTemplates(ctx context.Context) ([]PMTemplate, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, code, name, asset_category, checklist, interval_days, attrs FROM mes_pm_templates ORDER BY code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PMTemplate
	for rows.Next() {
		var t PMTemplate
		var checklist, attrs []byte
		if err := rows.Scan(&t.ID, &t.Code, &t.Name, &t.AssetCategory, &checklist, &t.IntervalDays, &attrs); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(checklist, &t.Checklist)
		t.Attrs = scanAttrs(attrs)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) ListPMSchedules(ctx context.Context, assetTag string) ([]PMSchedule, error) {
	q := `SELECT id, num, template_id, asset_tag, next_due_at, last_done_at, status FROM mes_pm_schedules WHERE 1=1`
	args := []any{}
	if assetTag != "" {
		q += ` AND asset_tag = $1`
		args = append(args, assetTag)
	}
	q += ` ORDER BY next_due_at`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PMSchedule
	for rows.Next() {
		var sch PMSchedule
		if err := rows.Scan(&sch.ID, &sch.Num, &sch.TemplateID, &sch.AssetTag, &sch.NextDueAt, &sch.LastDoneAt, &sch.Status); err != nil {
			return nil, err
		}
		out = append(out, sch)
	}
	return out, rows.Err()
}

func scanWorkOrderRow(row pgx.Row) (*WorkOrder, error) {
	var wo WorkOrder
	var attrs []byte
	err := row.Scan(&wo.ID, &wo.Num, &wo.Title, &wo.AssetTag, &wo.WOType, &wo.Priority, &wo.Status,
		&wo.Assignee, &wo.DueAt, &wo.CompletedAt, &attrs, &wo.CreatedAt, &wo.UpdatedAt)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	wo.Attrs = scanAttrs(attrs)
	return &wo, nil
}

func scanWorkOrders(rows pgx.Rows) ([]WorkOrder, error) {
	var out []WorkOrder
	for rows.Next() {
		var wo WorkOrder
		var attrs []byte
		if err := rows.Scan(&wo.ID, &wo.Num, &wo.Title, &wo.AssetTag, &wo.WOType, &wo.Priority, &wo.Status,
			&wo.Assignee, &wo.DueAt, &wo.CompletedAt, &attrs, &wo.CreatedAt, &wo.UpdatedAt); err != nil {
			return nil, err
		}
		wo.Attrs = scanAttrs(attrs)
		out = append(out, wo)
	}
	return out, rows.Err()
}
