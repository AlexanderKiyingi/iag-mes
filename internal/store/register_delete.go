package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"iag-mes/backend/internal/events"
)

type tableRef struct{ table, column, label string }

// registerDelete describes removing one row from a reference register.
type registerDelete struct {
	table  string // the register itself
	keyCol string // the column the key below matches
	key    string // the value to delete
	noun   string // what to call it in a refusal
	hint   string // what to do instead when it is in use
	refs   []tableRef
}

// deleteRegisterRow removes a register entry that nothing refers to.
//
// Some of these references are real foreign keys (mes_sections.plant_id,
// mes_assets.section_id) and some are bare TEXT codes that declare nothing
// (mes_technicians.plant_code and friends). The database stops the first kind
// and is indifferent to the second, so counting every reference here is what
// makes the two behave alike — and what lets the refusal say which rows are in
// the way instead of surfacing a foreign-key error.
//
// Which referencing tables a deployment actually holds is resolved once, up
// front. Querying a missing table inside the transaction aborts it and every
// statement after fails with 25P02, and migration 010 drops several of these
// tables when they are empty, so their presence varies between deployments.
func (s *Store) deleteRegisterRow(ctx context.Context, d registerDelete) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var exists bool
	err = tx.QueryRow(ctx,
		`SELECT true FROM `+d.table+` WHERE `+d.keyCol+` = $1 FOR UPDATE`, d.key).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	names := make([]string, 0, len(d.refs))
	for _, r := range d.refs {
		names = append(names, r.table)
	}
	present := map[string]bool{}
	rows, err := tx.Query(ctx, `
		SELECT table_name FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = ANY($1)`, names)
	if err != nil {
		return err
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		present[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	seen := map[string]bool{}
	var holding []string
	for _, r := range d.refs {
		if !present[r.table] {
			continue
		}
		var n int
		// Table and column come from the constant lists below, never from input.
		if err := tx.QueryRow(ctx,
			`SELECT COUNT(*)::int FROM `+r.table+` WHERE `+r.column+` = $1`, d.key).Scan(&n); err != nil {
			return err
		}
		if n > 0 && !seen[r.label] {
			seen[r.label] = true
			holding = append(holding, r.label)
		}
	}
	if len(holding) > 0 {
		return fmt.Errorf("%s %s still has %s — %s: %w",
			d.noun, d.key, strings.Join(holding, ", "), d.hint, ErrConflict)
	}

	if _, err := tx.Exec(ctx,
		`DELETE FROM `+d.table+` WHERE `+d.keyCol+` = $1`, d.key); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Tables that quote a factory by its code and declare nothing about it. Shop
// floors and shift patterns are not here: they hang off plant_id, so they are
// counted by join in DeletePlant.
var plantCodeReferences = []tableRef{
	{"mes_technicians", "plant_code", "technicians"},
	{"mes_shift_logs", "plant_code", "shift logs"},
	{"mes_kpi_snapshots", "plant_code", "KPI snapshots"},
	{"mes_energy_readings", "plant_code", "energy readings"},
}

// DeletePlant removes a factory that has nothing in it.
//
// A factory with shop floors, shift patterns or recorded history is refused and
// set inactive instead: its code is stamped on logs, snapshots and readings
// that would otherwise name a factory that no longer exists.
func (s *Store) DeletePlant(ctx context.Context, code string) error {
	code = strings.TrimSpace(code)
	if code == "" {
		return ErrBadInput
	}
	// Shop floors hang off plant_id, so they are counted by join rather than by
	// code. They are a real blocker: a shop floor holds machines, which hold
	// history.
	var floors int
	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM mes_sections sec
		JOIN mes_plants p ON p.id = sec.plant_id WHERE p.code = $1`, code).Scan(&floors); err != nil {
		return err
	}
	if floors > 0 {
		return fmt.Errorf("factory %s still has shop floors — empty it first, or set it inactive: %w",
			code, ErrConflict)
	}

	// Shift patterns are not a blocker. A roster is configuration of the
	// factory with no existence apart from it -- nothing references
	// mes_shift_definitions -- so it goes when the factory goes. Counting it as
	// a reference made a factory with no shop floors and no machines
	// undeletable, and no endpoint lists or removes a shift pattern, so there
	// was no way out at all.
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM mes_shift_definitions sd
		USING mes_plants p WHERE p.id = sd.plant_id AND p.code = $1`, code); err != nil {
		return err
	}
	return s.deleteRegisterRow(ctx, registerDelete{
		table: "mes_plants", keyCol: "code", key: code,
		noun: "factory", hint: "set it inactive instead of deleting it",
		refs: plantCodeReferences,
	})
}

// DeleteSection removes a shop floor with no machines on it.
//
// mes_assets.section_id is a real foreign key, so the database would stop this
// anyway — but it would stop it with a constraint error rather than a sentence,
// and a client cannot tell that apart from a server fault.
func (s *Store) DeleteSection(ctx context.Context, plantCode, sectionCode string) error {
	plantCode, sectionCode = strings.TrimSpace(plantCode), strings.TrimSpace(sectionCode)
	if plantCode == "" || sectionCode == "" {
		return ErrBadInput
	}
	var id string
	err := s.pool.QueryRow(ctx, `
		SELECT sec.id::text FROM mes_sections sec
		JOIN mes_plants p ON p.id = sec.plant_id
		WHERE p.code = $1 AND sec.code = $2`, plantCode, sectionCode).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return s.deleteRegisterRow(ctx, registerDelete{
		table: "mes_sections", keyCol: "id", key: id,
		noun: "shop floor", hint: "move them first",
		refs: []tableRef{{"mes_assets", "section_id", "machines"}, {"mes_lines", "section_id", "lines"}},
	})
}

// ---------------------------------------------------------------------------
// Records created by mistake
// ---------------------------------------------------------------------------
//
// These are history, not registers, and history is normally corrected rather
// than removed: a work order is completed or rejected, a downtime event is
// cancelled, a machine is retired. None of that erases the row, which is right
// for work that happened.
//
// It is wrong for work that did not. A probe, a test run, a reading typed
// against the wrong machine: those rows are not history, they are noise, and
// while they exist the machine they name cannot be removed and the shop floor
// under it cannot be emptied. Three QA pumps held exactly this position in
// production -- retired, unusable, and permanent, because the only thing
// standing in the way was a handful of rows nothing could delete.

// DeleteWorkOrder removes a work order raised by mistake.
//
// Only one that never started can go: draft, scheduled or open, never
// completed, and not the work order a fault report was triaged into. Once
// work starts, the warehouse issues parts against its number
// (wh_issues.work_order_ref) and procurement may buy parts for it, so a
// started, finished or fault-linked work order is cancelled instead.
//
// A schedule block pointing at it is a real foreign key, so the delete is
// refused rather than leaving the calendar entry hanging.
func (s *Store) DeleteWorkOrder(ctx context.Context, num string) error {
	num = strings.TrimSpace(num)
	if num == "" {
		return ErrBadInput
	}
	var id, status string
	var completed bool
	var scheduleID *uuid.UUID
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, status, completed_at IS NOT NULL, pm_schedule_id FROM mes_work_orders WHERE num = $1`, num).
		Scan(&id, &status, &completed, &scheduleID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	switch status {
	case "draft", "scheduled", "open":
	default:
		return fmt.Errorf("work order %s is %s; only one that never started can be deleted. Cancel it instead: %w",
			num, strings.ReplaceAll(status, "_", " "), ErrConflict)
	}
	if completed {
		return fmt.Errorf("work order %s has been completed before; cancel it instead: %w", num, ErrConflict)
	}
	var faults int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM mes_alerts WHERE attrs->>'kind' = $1 AND attrs->>'work_order' = $2`,
		FaultReportKind, num).Scan(&faults); err != nil {
		return err
	}
	if faults > 0 {
		return fmt.Errorf("work order %s was raised from %d fault report(s); cancel it instead so the report keeps its link: %w",
			num, faults, ErrConflict)
	}
	if err := s.deleteRegisterRow(ctx, registerDelete{
		table: "mes_work_orders", keyCol: "id", key: id,
		noun: "work order", hint: "it is scheduled, so cancel the block first",
		refs: []tableRef{{"mes_schedule_blocks", "work_order_id", "schedule blocks"}},
	}); err != nil {
		return err
	}
	// Cancelling it skipped the service already.
	if scheduleID != nil && status != "cancelled" {
		s.skipService(ctx, *scheduleID, num)
	}
	return nil
}

// DeleteDowntimeEvent removes a downtime event. Nothing references one, so the
// only question is whether it exists.
//
// An open stop took the machine down and told production so. Deleting only the
// row left both saying "down" with nothing left to end, so the machine is freed
// here and production is told the stop is over. The end carries the stop's own
// start time: it never happened, so it must not count as downtime.
//
// Another open stop on the same machine keeps it down.
func (s *Store) DeleteDowntimeEvent(ctx context.Context, id string) error {
	parsed, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return ErrBadInput
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var (
		tag, state string
		startedAt  time.Time
		endedAt    *time.Time
	)
	err = tx.QueryRow(ctx, `
		DELETE FROM mes_downtime_events WHERE id = $1
		RETURNING asset_tag, state, started_at, ended_at`, parsed).Scan(&tag, &state, &startedAt, &endedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if state == "open" && endedAt == nil {
		var stillDown bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM mes_downtime_events
			                WHERE asset_tag = $1 AND state = 'open' AND ended_at IS NULL)`, tag).Scan(&stillDown); err != nil {
			return err
		}
		if !stillDown {
			// A machine somebody retired or restarted meanwhile keeps its status.
			if _, err := tx.Exec(ctx,
				`UPDATE mes_assets SET status='idle', updated_at=NOW() WHERE tag=$1 AND status='down'`, tag); err != nil {
				return err
			}
			if s.bus != nil {
				if err := s.bus.PublishTx(ctx, tx, events.TypeDowntimeEnded, map[string]any{
					"asset_tag": tag,
					"timestamp": startedAt.UTC().Format(time.RFC3339),
					"deleted":   true,
				}, tag); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit(ctx)
}

// DeletePMSchedule removes a preventive-maintenance schedule.
//
// Work orders the schedule generated point back at it by a real foreign key
// (mes_work_orders.pm_schedule_id). Deleting it then used to fail on that
// constraint and come back as a 500 carrying the raw database error; it is
// refused with a sentence instead. A schedule that has run is part of the
// machine's record; to stop it running, pause it.
func (s *Store) DeletePMSchedule(ctx context.Context, id string) error {
	parsed, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return ErrBadInput
	}
	return s.deleteRegisterRow(ctx, registerDelete{
		table: "mes_pm_schedules", keyCol: "id", key: parsed.String(),
		noun: "schedule", hint: "it has run, so keep it, and pause it if it should not run",
		refs: []tableRef{{"mes_work_orders", "pm_schedule_id", "work orders"}},
	})
}

// DeleteEnergyReading removes one meter reading.
func (s *Store) DeleteEnergyReading(ctx context.Context, id string) error {
	return s.deleteByID(ctx, "mes_energy_readings", id)
}

// deleteByID removes one row of a table nothing refers to.
//
// The id is parsed as a uuid before it reaches the query: these are the only
// deletes here whose key comes straight from a URL, and a malformed one should
// be a 400 rather than a database error.
func (s *Store) deleteByID(ctx context.Context, table, id string) error {
	parsed, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return ErrBadInput
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM `+table+` WHERE id = $1`, parsed)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
