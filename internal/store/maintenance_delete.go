package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DeleteFaultReport removes a fault report raised by mistake.
//
// Only a report nobody has acted on can go: still new or seen, never made
// into a work order. Anything further along is history, and the way to close
// a report that needs no work is to reject it, which keeps the row and the
// reason.
//
// A report that said the machine stopped opened a downtime event. While that
// event exists the report is refused: deleting the report would leave a
// stoppage nobody can trace back, and deleting the stoppage silently would
// erase lost minutes that may have been real. The stoppage is deleted (or
// kept) on its own, from the machine's page, and then the report can go.
func (s *Store) DeleteFaultReport(ctx context.Context, id string) error {
	parsed, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return ErrBadInput
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var status, workOrder, downtime string
	err = tx.QueryRow(ctx, `
		SELECT status, COALESCE(attrs->>'work_order', attrs->>'previous_work_order', ''), COALESCE(attrs->>'downtime_event_id', '')
		FROM mes_alerts WHERE id = $1 AND attrs->>'kind' = $2
		FOR UPDATE`, parsed, FaultReportKind).Scan(&status, &workOrder, &downtime)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if workOrder != "" {
		return fmt.Errorf("this report was made into work order %s, so it is kept — reject it instead if it needs no work: %w", workOrder, ErrConflict)
	}
	if status != "new" && status != "ack" {
		return fmt.Errorf("this report is %s, so it is a record of what was decided — it cannot be deleted: %w", status, ErrConflict)
	}
	if dID, perr := uuid.Parse(downtime); perr == nil {
		var still bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM mes_downtime_events WHERE id = $1)`, dID).Scan(&still); err != nil {
			return err
		}
		if still {
			return fmt.Errorf("this report logged the machine as stopped — delete that stoppage from the machine's page first, or reject the report instead: %w", ErrConflict)
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM mes_alerts WHERE id = $1`, parsed); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeletePMTemplate removes a maintenance procedure nothing uses.
//
// Schedules point at a template by a real foreign key; open work orders made
// from it name it by code in attrs and still follow its checklist. Either
// keeps it. Completed and cancelled jobs keep a copy of the checklist and the
// code as text, so they do not.
func (s *Store) DeletePMTemplate(ctx context.Context, id string) error {
	parsed, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return ErrBadInput
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var code string
	err = tx.QueryRow(ctx, `SELECT code FROM mes_pm_templates WHERE id = $1 FOR UPDATE`, parsed).Scan(&code)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	var schedules, open int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*)::int FROM mes_pm_schedules WHERE template_id = $1`, parsed).Scan(&schedules); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM mes_work_orders
		WHERE attrs->>'pm_template' = $1 AND status NOT IN ('completed', 'cancelled')`, code).Scan(&open); err != nil {
		return err
	}
	var holding []string
	if schedules > 0 {
		holding = append(holding, plural(schedules, "schedule"))
	}
	if open > 0 {
		holding = append(holding, plural(open, "open work order"))
	}
	var bigger string
	err = tx.QueryRow(ctx, `
		SELECT name FROM mes_pm_templates WHERE EXISTS (
			SELECT 1 FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(attrs->'includes') = 'array' THEN attrs->'includes' ELSE '[]' END) c
			WHERE lower(c) = lower($1)) ORDER BY code LIMIT 1`, code).Scan(&bigger)
	if err == nil {
		return fmt.Errorf("procedure %s is done as part of %s; take it off there first: %w", code, bigger, ErrConflict)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if len(holding) > 0 {
		return fmt.Errorf("procedure %s is used by %s — remove its schedules and finish or cancel its work orders first: %w",
			code, strings.Join(holding, " and "), ErrConflict)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM mes_pm_templates WHERE id = $1`, parsed); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
