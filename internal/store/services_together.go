package store

// Services that overlap. A procedure can name smaller ones it takes in
// (attrs.includes, a list of procedure codes): a yearly service that takes in
// the monthly one. Its job then carries the smaller one's steps, parts and time
// as well, and finishing it counts as both, so a machine due for both gets one
// job. attrs.join_days is how many days a smaller service waits for it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const maxJoinDays = 60

// includedService is a smaller service a job takes in, kept in the job's
// attrs.includes. ID is empty when the machine has no schedule for it: its
// steps are still done, and there is no schedule to move on.
type includedService struct {
	ID       string `json:"id,omitempty"`
	Schedule string `json:"schedule,omitempty"`
	Code     string `json:"code"`
	Name     string `json:"name"`
}

// DoneWith is the bigger service a schedule's next one is done together with.
type DoneWith struct {
	Schedule  string    `json:"schedule"`
	Procedure string    `json:"procedure"`
	WorkOrder string    `json:"work_order,omitempty"`
	DueAt     time.Time `json:"due_at,omitzero"`
	// Waiting: it is not late while it waits.
	Waiting bool `json:"waiting"`
}

func includesOf(t PMTemplate) []string {
	raw, _ := t.Attrs["includes"].([]any)
	out := []string{}
	for _, v := range raw {
		if c := text(v); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func joinTime(t PMTemplate) time.Duration {
	if v := templateFloat(t, "join_days"); v != nil {
		return time.Duration(*v) * 24 * time.Hour
	}
	return 0
}

// normalizeIncludes checks the shape of attrs.includes and attrs.join_days when
// they are written: each code once. Null or an empty list clears it.
func normalizeIncludes(attrs map[string]any) error {
	if raw, ok := attrs["includes"]; ok {
		list, isList := raw.([]any)
		if raw != nil && !isList {
			return fmt.Errorf("%w: includes is a list of procedure numbers", ErrBadInput)
		}
		out := []any{}
		for _, v := range list {
			c := text(v)
			if c == "" {
				return fmt.Errorf("%w: includes is a list of procedure numbers", ErrBadInput)
			}
			if !slices.ContainsFunc(out, func(o any) bool { return strings.EqualFold(text(o), c) }) {
				out = append(out, c)
			}
		}
		attrs["includes"] = out
	}
	if raw, ok := attrs["join_days"]; ok && raw != nil {
		v := numberAttr(raw)
		if v == nil || *v < 0 || *v > maxJoinDays || *v != math.Trunc(*v) {
			return fmt.Errorf("%w: the days a smaller service waits are a whole number from 0 to %d", ErrBadInput, maxJoinDays)
		}
		attrs["join_days"] = *v
	}
	return nil
}

type templates map[string]PMTemplate // by code, upper case

func byCode(list []PMTemplate) templates {
	out := templates{}
	for _, t := range list {
		out[strings.ToUpper(t.Code)] = t
	}
	return out
}

// takenIn is every procedure t takes in, directly or through another, nearest
// first. A loop ends where it began.
func (all templates) takenIn(t PMTemplate) []PMTemplate {
	seen := map[string]bool{strings.ToUpper(t.Code): true}
	out := []PMTemplate{}
	queue := includesOf(t)
	for len(queue) > 0 {
		key := strings.ToUpper(queue[0])
		queue = queue[1:]
		inner, ok := all[key]
		if !ok || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, inner)
		queue = append(queue, includesOf(inner)...)
	}
	return out
}

// checkIncludes refuses a procedure that takes in one it can't stand in for,
// and a change that would leave one taking it in wrong.
func checkIncludes(ctx context.Context, tx pgx.Tx, t PMTemplate) error {
	rows, err := tx.Query(ctx, `SELECT id, code, name, asset_category, interval_days, attrs FROM mes_pm_templates`)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (PMTemplate, error) {
		var o PMTemplate
		var attrs []byte
		err := r.Scan(&o.ID, &o.Code, &o.Name, &o.AssetCategory, &o.IntervalDays, &attrs)
		o.Attrs = scanAttrs(attrs)
		return o, err
	})
	if err != nil {
		return err
	}
	all := byCode(list)
	if t.Code != "" {
		all[strings.ToUpper(t.Code)] = t
	}
	takes := func(big PMTemplate, code string) error {
		small, ok := all[strings.ToUpper(code)]
		switch {
		case !ok:
			return fmt.Errorf("%w: there is no procedure %s", ErrBadInput, code)
		case strings.EqualFold(big.Code, small.Code):
			return fmt.Errorf("%w: a procedure can't take in itself", ErrBadInput)
		case IsCommissioningTemplate(big) || IsCommissioningTemplate(small):
			return fmt.Errorf("%w: only regular services can be done together, not commissioning tests", ErrBadInput)
		case strings.TrimSpace(small.AssetCategory) != "" && !strings.EqualFold(strings.TrimSpace(small.AssetCategory), strings.TrimSpace(big.AssetCategory)):
			return fmt.Errorf("%w: %s is for machines of type %s only, so %s can't take it in", ErrBadInput, small.Name, small.AssetCategory, big.Name)
		}
		// Doing the bigger one counts as the smaller one, so a rarer service
		// taken in would be marked done without its time having come.
		bigHours, smallHours := intervalHoursOf(big), intervalHoursOf(small)
		if (big.IntervalDays > 0 && small.IntervalDays > big.IntervalDays) || (bigHours > 0 && smallHours > bigHours) {
			return fmt.Errorf("%w: %s is done less often than %s, so it can't be part of it", ErrBadInput, small.Name, big.Name)
		}
		for _, inner := range all.takenIn(small) {
			if big.Code != "" && strings.EqualFold(inner.Code, big.Code) {
				return fmt.Errorf("%w: %s already takes in %s", ErrBadInput, small.Name, big.Name)
			}
		}
		return nil
	}
	for _, code := range includesOf(t) {
		if err := takes(t, code); err != nil {
			return err
		}
	}
	for _, big := range all {
		if t.Code == "" || strings.EqualFold(big.Code, t.Code) {
			continue
		}
		for _, code := range includesOf(big) {
			if strings.EqualFold(code, t.Code) {
				if err := takes(big, code); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// withIncluded is a procedure with the ones it takes in added: their steps,
// unless it lists the same one itself, their parts and hours, and what they say
// about safety.
func withIncluded(t PMTemplate, inner []PMTemplate) PMTemplate {
	if len(inner) == 0 {
		return t
	}
	attrs := map[string]any{}
	for k, v := range t.Attrs {
		attrs[k] = v
	}
	stepKey := func(item any) string {
		one := map[string]any{"checklist": []any{item}}
		steps, limits := checklistSteps(one), checklistLimits(one)
		if len(steps) == 0 || len(limits) == 0 {
			return ""
		}
		return strings.ToLower(steps[0]) + "|" + limits[0].String()
	}
	steps := slices.Clone(t.Checklist)
	had := map[string]bool{}
	for _, s := range steps {
		had[stepKey(s)] = true
	}
	parts := TemplateParts(t)
	hours, crew := 0.0, 0.0
	if v := templateFloat(t, "estimated_hours"); v != nil {
		hours = *v
	}
	if v := templateFloat(t, "crew_size"); v != nil {
		crew = *v
	}
	for _, in := range inner {
		for _, s := range in.Checklist {
			if k := stepKey(s); k != "" && !had[k] {
				had[k] = true
				steps = append(steps, s)
			}
		}
		for _, p := range TemplateParts(in) {
			if i := slices.IndexFunc(parts, func(q PlannedPart) bool { return strings.EqualFold(q.SKU, p.SKU) }); i >= 0 {
				parts[i].Qty += p.Qty
			} else {
				parts = append(parts, p)
			}
		}
		// Without the bigger one's own time the sum would look like its whole time.
		if v := templateFloat(in, "estimated_hours"); v != nil && hours > 0 {
			hours += *v
		}
		if v := templateFloat(in, "crew_size"); v != nil {
			crew = max(crew, *v)
		}
		for _, k := range []string{"safety", "notes"} {
			mine, theirs := text(attrs[k]), text(in.Attrs[k])
			switch {
			case theirs == "" || strings.Contains(strings.ToLower(mine), strings.ToLower(theirs)):
			case mine == "":
				attrs[k] = theirs
			default:
				attrs[k] = mine + "\n" + theirs
			}
		}
		if files, _ := in.Attrs["attachments"].([]any); len(files) > 0 {
			mine, _ := attrs["attachments"].([]any)
			attrs["attachments"] = append(slices.Clone(mine), files...)
		}
	}
	list := make([]any, 0, len(parts))
	for _, p := range parts {
		list = append(list, map[string]any{"sku": p.SKU, "qty": p.Qty})
	}
	attrs["parts"] = list
	if hours > 0 {
		attrs["estimated_hours"] = hours
	}
	if crew > 0 {
		attrs["crew_size"] = crew
	}
	t.Checklist, t.Attrs = steps, attrs
	return t
}

// serviceJobSQL finds work orders that do a schedule's service: its own, or a
// bigger one's that takes it in. $1 is the schedule.
const serviceJobSQL = `FROM mes_work_orders
	WHERE (pm_schedule_id = $1 OR attrs->'includes' @> jsonb_build_array(jsonb_build_object('id', $1::text)))
	  AND status NOT IN ('completed', 'cancelled')`

func openServiceJob(ctx context.Context, q rowQuerier, id uuid.UUID) (string, error) {
	var num string
	err := q.QueryRow(ctx, `SELECT num `+serviceJobSQL+` ORDER BY created_at DESC LIMIT 1`, id).Scan(&num)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return num, err
}

// lockSchedules locks schedules in one order whoever asks, so two jobs on one
// machine wait for each other rather than deadlock.
func lockSchedules(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM mes_pm_schedules WHERE id = ANY($1) ORDER BY id FOR UPDATE`, ids)
	return err
}

// innerSchedules is a machine's schedules for the given procedures, by
// procedure.
func (s *Store) innerSchedules(ctx context.Context, tag string, inner []PMTemplate) (map[uuid.UUID]PMSchedule, error) {
	out := map[uuid.UUID]PMSchedule{}
	if len(inner) == 0 {
		return out, nil
	}
	list, err := s.ListPMSchedules(ctx, tag)
	for _, sch := range list {
		if slices.ContainsFunc(inner, func(t PMTemplate) bool { return t.ID == sch.TemplateID }) {
			out[sch.TemplateID] = sch
		}
	}
	return out, err
}

// takeIn settles, with the schedules locked, which smaller services a job does:
// not one that is paused, and not one whose own job is already open.
func takeIn(ctx context.Context, tx pgx.Tx, inner []PMTemplate, on map[uuid.UUID]PMSchedule) ([]PMTemplate, []includedService, error) {
	var does []PMTemplate
	var list []includedService
	for _, t := range inner {
		entry := includedService{Code: t.Code, Name: t.Name}
		if sch, ok := on[t.ID]; ok {
			var paused bool
			err := tx.QueryRow(ctx, `SELECT paused_at IS NOT NULL FROM mes_pm_schedules WHERE id = $1`, sch.ID).Scan(&paused)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return nil, nil, err
			}
			if err == nil {
				open, err := openServiceJob(ctx, tx, sch.ID)
				if err != nil {
					return nil, nil, err
				}
				if paused || open != "" {
					continue
				}
				entry.ID, entry.Schedule = sch.ID.String(), sch.Num
			}
		}
		does = append(does, t)
		list = append(list, entry)
	}
	return does, list, nil
}

func includedServices(attrs map[string]any) []includedService {
	raw, err := json.Marshal(attrs["includes"])
	if err != nil {
		return nil
	}
	var out []includedService
	_ = json.Unmarshal(raw, &out)
	return out
}

// advanceIncluded moves on the smaller services a finished job took in. One
// that has since been given a job of its own is left to that job.
func advanceIncluded(ctx context.Context, tx pgx.Tx, wo *WorkOrder, own uuid.UUID) error {
	ids := []uuid.UUID{}
	for _, in := range includedServices(wo.Attrs) {
		if id, err := uuid.Parse(in.ID); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if err := lockSchedules(ctx, tx, append([]uuid.UUID{own}, ids...)); err != nil {
		return err
	}
	for _, id := range ids {
		// This job is already written as completed, so it is not among them.
		open, err := openServiceJob(ctx, tx, id)
		if err != nil {
			return err
		}
		if open != "" {
			continue
		}
		if err := advanceSchedule(ctx, tx, id, false, true); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err // no rows: the schedule was removed meanwhile
		}
	}
	return nil
}

// nextAfterBigger is a smaller service's next date when it was done as part of
// a bigger one. A date that was still more than half an interval away is kept;
// moving it on as well would leave the machine far longer than its interval.
func nextAfterBigger(due time.Time, intervalDays int, fixed bool, done time.Time) time.Time {
	if fixed && due.Sub(done) > time.Duration(intervalDays)*12*time.Hour {
		return due
	}
	return nextDueAfter(due, intervalDays, fixed, done)
}

// ServicesDoneTogether lists the schedules whose next service is done by a
// bigger one's job: one already open that takes it in, or one about to be due.
func (s *Store) ServicesDoneTogether(ctx context.Context) (map[uuid.UUID]DoneWith, error) {
	out := map[uuid.UUID]DoneWith{}
	list, err := s.ListPMTemplates(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(list, func(t PMTemplate) bool { return len(includesOf(t)) > 0 }) {
		// A job raised before the link was taken off still does both.
		var still bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mes_work_orders
			WHERE attrs ? 'includes' AND status NOT IN ('completed', 'cancelled'))`).Scan(&still); err != nil || !still {
			return out, err
		}
	}
	all := byCode(list)
	byID := map[uuid.UUID]PMTemplate{}
	for _, t := range list {
		byID[t.ID] = t
	}
	schedules, err := s.ListPMSchedules(ctx, "")
	if err != nil {
		return nil, err
	}
	known := map[uuid.UUID]PMSchedule{}
	on := map[string][]PMSchedule{}
	for _, sch := range schedules {
		known[sch.ID] = sch
		on[sch.AssetTag] = append(on[sch.AssetTag], sch)
	}

	now := time.Now().UTC()
	rows, err := s.pool.Query(ctx, `
		SELECT num, pm_schedule_id, due_at, attrs FROM mes_work_orders
		WHERE pm_schedule_id IS NOT NULL AND status NOT IN ('completed', 'cancelled') ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	open := map[uuid.UUID]bool{}
	for rows.Next() {
		var num string
		var id uuid.UUID
		var due *time.Time
		var raw []byte
		if err := rows.Scan(&num, &id, &due, &raw); err != nil {
			return nil, err
		}
		open[id] = true
		big := known[id]
		tpl := byID[big.TemplateID]
		for _, in := range includedServices(scanAttrs(raw)) {
			small, err := uuid.Parse(in.ID)
			if err != nil {
				continue
			}
			with := DoneWith{Schedule: big.Num, Procedure: tpl.Name, WorkOrder: num}
			if due != nil {
				with.DueAt = *due
				mine := known[small].NextDueAt
				with.Waiting = now.Before(due.Add(serviceLead)) && (mine.IsZero() || !due.After(mine.Add(serviceLead+joinTime(tpl))))
			}
			out[small] = with
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	retired, err := s.RetiredMachines(ctx)
	if err != nil {
		return nil, err
	}
	for _, big := range schedules {
		tpl := byID[big.TemplateID]
		inner := all.takenIn(tpl)
		if len(inner) == 0 || open[big.ID] || big.PausedAt != nil || retired[big.AssetTag] {
			continue
		}
		due := big.NextDueAt
		soon := !due.IsZero() && !due.After(now.Add(serviceLead+joinTime(tpl)))
		if !soon {
			meter, err := s.MeterStatusFor(ctx, big, tpl)
			if err != nil {
				return nil, err
			}
			if meter == nil || (meter.State != "due" && meter.State != "due_soon") {
				continue
			}
			due = now
		}
		for _, sch := range on[big.AssetTag] {
			if open[sch.ID] || sch.PausedAt != nil || !slices.ContainsFunc(inner, func(t PMTemplate) bool { return t.ID == sch.TemplateID }) {
				continue
			}
			if had, ok := out[sch.ID]; ok && (had.WorkOrder != "" || !due.Before(had.DueAt)) {
				continue
			}
			out[sch.ID] = DoneWith{Schedule: big.Num, Procedure: tpl.Name, DueAt: due, Waiting: true}
		}
	}
	return out, nil
}
