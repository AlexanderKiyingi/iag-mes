package store

// Planned services: the rules a procedure (mes_pm_templates) and a schedule
// (mes_pm_schedules) are held to, and the job a schedule raises.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const maxIntervalDays = 3650

// checkTemplate refuses a procedure nothing could be planned from.
func checkTemplate(t PMTemplate) error {
	if strings.TrimSpace(t.Name) == "" {
		return fmt.Errorf("%w: give the procedure a name", ErrBadInput)
	}
	if t.IntervalDays < 0 || t.IntervalDays > maxIntervalDays {
		return fmt.Errorf("%w: the days between services are a number from 1 to %d", ErrBadInput, maxIntervalDays)
	}
	hours := intervalHoursOf(t)
	if hours < 0 {
		return fmt.Errorf("%w: the running hours between services can't be below 0", ErrBadInput)
	}
	if t.IntervalDays == 0 && hours == 0 && !IsCommissioningTemplate(t) {
		return fmt.Errorf("%w: say how often it is done: every so many days, every so many running hours, or both", ErrBadInput)
	}
	return nil
}

// sameType says whether a procedure suits a machine. One with no type suits any.
func sameType(t PMTemplate, category string) bool {
	want := strings.TrimSpace(t.AssetCategory)
	return want == "" || strings.EqualFold(want, strings.TrimSpace(category))
}

// checkSchedule refuses a service put on a machine it cannot be done on.
func (s *Store) checkSchedule(ctx context.Context, tpl PMTemplate, tag string) error {
	if IsCommissioningTemplate(tpl) {
		return fmt.Errorf("%w: a commissioning procedure is done once, when a machine goes in; raise a commissioning work order instead", ErrBadInput)
	}
	a, err := s.GetAssetByTag(ctx, tag)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: there is no machine %s", ErrBadInput, tag)
	}
	if err != nil {
		return err
	}
	if strings.EqualFold(a.Status, "retired") {
		return fmt.Errorf("%w: %s is retired", ErrConflict, tag)
	}
	if !sameType(tpl, a.Category) {
		is := strings.TrimSpace(a.Category)
		if is == "" {
			is = "not given a type"
		}
		return fmt.Errorf("%w: %s is for machines of type %s, and %s is %s", ErrBadInput, tpl.Name, tpl.AssetCategory, tag, is)
	}
	return nil
}

// CreatePMSchedule puts a procedure on a machine, once.
func (s *Store) CreatePMSchedule(ctx context.Context, sch PMSchedule) (*PMSchedule, error) {
	tpl, err := s.GetPMTemplate(ctx, sch.TemplateID)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("%w: pick a procedure from the list", ErrBadInput)
	}
	if err != nil {
		return nil, err
	}
	sch.AssetTag = strings.TrimSpace(sch.AssetTag)
	if err := s.checkSchedule(ctx, *tpl, sch.AssetTag); err != nil {
		return nil, err
	}
	if sch.Attrs == nil {
		sch.Attrs = map[string]any{}
	}
	if err := s.ResolveTeam(ctx, sch.Attrs); err != nil {
		return nil, err
	}
	var due *time.Time
	if tpl.IntervalDays > 0 {
		due = &sch.NextDueAt
		if due.IsZero() {
			now := time.Now().UTC()
			due = &now
		}
	}
	attrs, _ := json.Marshal(sch.Attrs)
	out, err := scanPMSchedule(s.pool.QueryRow(ctx, `
		INSERT INTO mes_pm_schedules (template_id, asset_tag, next_due_at, status, attrs)
		VALUES ($1,$2,$3,COALESCE(NULLIF($4,''),'scheduled'),$5::jsonb)
		RETURNING `+pmScheduleColumns, sch.TemplateID, sch.AssetTag, due, sch.Status, attrs))
	if _, taken := IsUniqueViolation(err); taken {
		return nil, fmt.Errorf("%w: %s already has this procedure on a schedule", ErrConflict, sch.AssetTag)
	}
	return out, err
}

// checkTemplateChange refuses an edit that would leave the machines already on
// the procedure with a service that isn't theirs.
func checkTemplateChange(ctx context.Context, tx pgx.Tx, t PMTemplate) error {
	rows, err := tx.Query(ctx, `
		SELECT s.asset_tag, COALESCE(a.category, '') FROM mes_pm_schedules s
		JOIN mes_assets a ON a.tag = s.asset_tag WHERE s.template_id = $1 ORDER BY s.asset_tag`, t.ID)
	if err != nil {
		return err
	}
	on, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var v [2]string
		return v, r.Scan(&v[0], &v[1])
	})
	if err != nil {
		return err
	}
	for _, m := range on {
		if IsCommissioningTemplate(t) {
			return fmt.Errorf("%w: it is on a schedule for %s, so it can't become a commissioning procedure", ErrConflict, m[0])
		}
		if !sameType(t, m[1]) {
			return fmt.Errorf("%w: it is on a schedule for %s, which is not of type %s", ErrConflict, m[0], t.AssetCategory)
		}
	}
	return nil
}

// ServiceJob is what may be said about a schedule's job when it is raised by
// hand. What is left out comes from the schedule and its procedure.
type ServiceJob struct {
	DueAt       *time.Time `json:"due_at"`
	Priority    string     `json:"priority"`
	TeamID      string     `json:"team_id"`
	Assignee    string     `json:"assignee"`
	Description string     `json:"description"`
}

// RaiseServiceJob raises a schedule's next job now. It is that service's job:
// finishing it moves the schedule on, and no second one is raised meanwhile.
func (s *Store) RaiseServiceJob(ctx context.Context, id uuid.UUID, in ServiceJob, actor string) (*WorkOrder, error) {
	sch, err := s.pmScheduleByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if sch.PausedAt != nil {
		return nil, fmt.Errorf("%w: %s is paused; resume it first", ErrConflict, sch.Num)
	}
	retired, err := s.RetiredMachines(ctx)
	if err != nil {
		return nil, err
	}
	if retired[sch.AssetTag] {
		return nil, fmt.Errorf("%w: %s is retired", ErrConflict, sch.AssetTag)
	}
	tpl, err := s.GetPMTemplate(ctx, sch.TemplateID)
	if err != nil {
		return nil, err
	}
	due := sch.NextDueAt
	if due.IsZero() {
		due = time.Now().UTC()
	}
	return s.raiseServiceJob(ctx, *sch, *tpl, due, &in, actor)
}

// goesTo is who a schedule's job is for: the machine's own choice, or else the
// procedure's usual one.
func goesTo(attrs ...map[string]any) (team, person string) {
	for _, a := range attrs {
		team = teamIDOf(a)
		person, _ = a["assignee"].(string)
		person = strings.TrimSpace(person)
		if team != "" {
			return team, ""
		}
		if person != "" {
			return "", person
		}
	}
	return "", ""
}

// procedureAttrs is what a job takes from its procedure.
func procedureAttrs(tpl PMTemplate) map[string]any {
	attrs := map[string]any{"checklist": tpl.Checklist, "pm_template": tpl.Code}
	for from, to := range map[string]string{"notes": "description", "safety": "safety"} {
		if v, _ := tpl.Attrs[from].(string); strings.TrimSpace(v) != "" {
			attrs[to] = v
		}
	}
	for from, to := range map[string]string{"estimated_hours": "estimatedHours", "crew_size": "crew_size"} {
		if v := templateFloat(tpl, from); v != nil {
			attrs[to] = *v
		}
	}
	if files, _ := tpl.Attrs["attachments"].([]any); len(files) > 0 {
		attrs["attachments"] = files
	}
	// The procedure's parts are the job's planned parts (planned_parts.go).
	if parts := TemplateParts(tpl); len(parts) > 0 {
		attrs["parts_planned"] = parts
		attrs["partsRequired"] = partsLine(parts)
	}
	return attrs
}

// raiseServiceJob writes the job. `by` is nil when the hourly check raises it.
// The schedule's row is locked while it looks for an open job, so two people,
// or a person and the hourly check, never raise the same service twice. Smaller
// services the procedure takes in are done in the same job
// (services_together.go).
func (s *Store) raiseServiceJob(ctx context.Context, sch PMSchedule, tpl PMTemplate, due time.Time, by *ServiceJob, actor string) (*WorkOrder, error) {
	priority := "medium"
	attrs := map[string]any{}
	extra := ""
	team, person := goesTo(sch.Attrs, tpl.Attrs)
	if by == nil {
		attrs["auto_generated"] = true
	} else {
		attrs["raised_by"] = actor
		if by.DueAt != nil {
			due = *by.DueAt
		}
		if by.Priority != "" {
			p, ok := Canonical(WorkOrderPriorities, by.Priority)
			if !ok {
				return nil, fmt.Errorf("%w: priority must be one of: %s", ErrBadInput, Allowed(WorkOrderPriorities))
			}
			priority = p
		}
		if by.TeamID != "" || by.Assignee != "" {
			team, person = goesTo(map[string]any{"team_id": by.TeamID, "assignee": by.Assignee})
		}
		extra = strings.TrimSpace(by.Description)
	}
	if team != "" {
		attrs["team_id"] = team
		if err := s.ResolveTeam(ctx, attrs); err != nil {
			// A service is not missed because its team is gone.
			if by != nil && by.TeamID != "" {
				return nil, err
			}
			delete(attrs, "team_id")
			delete(attrs, "team")
		}
	}
	var assignee *string
	if person != "" {
		assignee = &person
	}

	num, err := s.NextWorkOrderNum(ctx)
	if err != nil {
		return nil, err
	}
	// The smaller services this one takes in, and their schedules here.
	all, err := s.ListPMTemplates(ctx)
	if err != nil {
		return nil, err
	}
	inner := byCode(all).takenIn(tpl)
	smaller, err := s.innerSchedules(ctx, sch.AssetTag, inner)
	if err != nil {
		return nil, err
	}
	ids := []uuid.UUID{sch.ID}
	for _, x := range smaller {
		ids = append(ids, x.ID)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := lockSchedules(ctx, tx, ids); err != nil {
		return nil, err
	}
	open, err := openServiceJob(ctx, tx, sch.ID)
	if err != nil {
		return nil, err
	}
	if open != "" {
		return nil, fmt.Errorf("%w: %s is already open for this service", ErrConflict, open)
	}
	does, included, err := takeIn(ctx, tx, inner, smaller)
	if err != nil {
		return nil, err
	}
	for k, v := range procedureAttrs(withIncluded(tpl, does)) {
		attrs[k] = v
	}
	attrs["pm_schedule"] = sch.Num
	if len(included) > 0 {
		attrs["includes"] = included
	}
	if extra != "" {
		if had := text(attrs["description"]); had != "" {
			extra = had + "\n" + extra
		}
		attrs["description"] = extra
	}
	raw, err := json.Marshal(attrs)
	if err != nil {
		return nil, err
	}
	wo, err := scanWorkOrderRow(tx.QueryRow(ctx, `
		INSERT INTO mes_work_orders (num, title, asset_tag, wo_type, priority, status, assignee, due_at, attrs, pm_schedule_id)
		VALUES ($1,$2,$3,'preventive',$4,'open',$5,$6,$7::jsonb,$8)
		RETURNING id, num, title, asset_tag, wo_type, priority, status, assignee, due_at, completed_at, attrs, created_at, updated_at`,
		num, fmt.Sprintf("%s — %s", tpl.Name, sch.AssetTag), sch.AssetTag, priority, assignee, due, raw, sch.ID))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.NotifyAssigned(ctx, wo)
	s.NotifyTeam(ctx, wo)
	return wo, nil
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
