package store

// Taking a machine out of the register. Someone asks with a reason, and a
// second person approves or refuses. An approved machine is retired, or deleted
// when nothing was ever recorded on it.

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

// MachineRemoval is one request to take a machine out of the register.
type MachineRemoval struct {
	ID            uuid.UUID  `json:"id"`
	AssetTag      string     `json:"asset_tag"`
	MachineName   string     `json:"machine_name"`
	PlantCode     string     `json:"plant_code"`
	Reason        string     `json:"reason"`
	Status        string     `json:"status"`
	Outcome       string     `json:"outcome,omitempty"`
	RequestedBy   string     `json:"requested_by"`
	RequestedByID string     `json:"-"`
	RequestedAt   time.Time  `json:"requested_at"`
	DecidedBy     string     `json:"decided_by,omitempty"`
	DecidedAt     *time.Time `json:"decided_at,omitempty"`
	DecisionNote  string     `json:"decision_note,omitempty"`
}

// Person is who is asking or deciding: the name shown, and the account.
type Person struct{ Name, ID string }

const removalColumns = `id, asset_tag, machine_name, plant_code, reason, status, outcome,
	requested_by, requested_by_id, requested_at, decided_by, decided_at, decision_note`

func scanRemoval(row pgx.CollectableRow) (MachineRemoval, error) {
	var r MachineRemoval
	err := row.Scan(&r.ID, &r.AssetTag, &r.MachineName, &r.PlantCode, &r.Reason, &r.Status, &r.Outcome,
		&r.RequestedBy, &r.RequestedByID, &r.RequestedAt, &r.DecidedBy, &r.DecidedAt, &r.DecisionNote)
	return r, err
}

// MachineRemovals lists requests, newest first; an empty tag or status means any.
func (s *Store) MachineRemovals(ctx context.Context, tag, status string) ([]MachineRemoval, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+removalColumns+` FROM mes_machine_removals
		WHERE ($1 = '' OR asset_tag = $1) AND ($2 = '' OR status = $2)
		ORDER BY requested_at DESC LIMIT 500`, strings.TrimSpace(tag), strings.TrimSpace(status))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanRemoval)
}

// removable refuses a machine that is still in use.
func (s *Store) removable(ctx context.Context, tx pgx.Tx, tag string) error {
	line, err := s.machineLine(ctx, tag)
	if err != nil {
		return err
	}
	var holding []string
	if line != "" {
		holding = append(holding, "it is on "+line)
	}
	var jobs, stops int
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT COUNT(*) FROM mes_work_orders WHERE asset_tag = $1 AND status NOT IN ('completed', 'cancelled')),
		       (SELECT COUNT(*) FROM mes_downtime_events WHERE asset_tag = $1 AND ended_at IS NULL AND state <> 'cancelled')`, tag).Scan(&jobs, &stops); err != nil {
		return err
	}
	if jobs > 0 {
		holding = append(holding, fmt.Sprintf("it has %d open work order(s)", jobs))
	}
	if stops > 0 {
		holding = append(holding, "it has a stop that has not ended")
	}
	if len(holding) > 0 {
		return fmt.Errorf("%w: %s cannot be removed yet: %s", ErrConflict, tag, strings.Join(holding, ", "))
	}
	return nil
}

// RequestMachineRemoval asks for a machine to be taken out of the register.
func (s *Store) RequestMachineRemoval(ctx context.Context, tag, reason string, by Person) (*MachineRemoval, error) {
	if reason = strings.TrimSpace(reason); reason == "" {
		return nil, fmt.Errorf("%w: say why the machine is being removed", ErrBadInput)
	}
	m, err := s.GetAssetByTag(ctx, strings.TrimSpace(tag))
	if err != nil {
		return nil, err
	}
	if m.Status == "retired" {
		return nil, fmt.Errorf("%w: %s is already retired", ErrConflict, m.Tag)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := s.removable(ctx, tx, m.Tag); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		INSERT INTO mes_machine_removals (asset_tag, machine_name, plant_code, reason, requested_by, requested_by_id)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (asset_tag) WHERE status = 'waiting' DO NOTHING
		RETURNING `+removalColumns, m.Tag, m.Name, m.PlantCode, reason, by.Name, by.ID)
	if err != nil {
		return nil, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanRemoval)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: a request to remove %s is already waiting", ErrConflict, m.Tag)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.Notify(ctx, Notice{
		Audience: AudienceApprovals,
		Title:    "Approve removing a machine: " + m.Tag,
		Message:  fmt.Sprintf("%s asks to remove %s (%s). Reason: %s.", by.Name, m.Name, m.Tag, reason),
		Key:      m.Tag,
	})
	return &r, nil
}

// waitingRemoval locks a request that has not been decided.
func waitingRemoval(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*MachineRemoval, error) {
	rows, err := tx.Query(ctx, `SELECT `+removalColumns+` FROM mes_machine_removals WHERE id = $1 FOR UPDATE`, id)
	if err != nil {
		return nil, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanRemoval)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err == nil && r.Status != "waiting" {
		return nil, fmt.Errorf("%w: this request was already %s", ErrConflict, r.Status)
	}
	return &r, err
}

// DecideMachineRemoval approves or refuses a request. The person who asked
// cannot decide it, and a refusal says why.
func (s *Store) DecideMachineRemoval(ctx context.Context, id uuid.UUID, approve bool, note string, by Person) (*MachineRemoval, error) {
	note = strings.TrimSpace(note)
	if !approve && note == "" {
		return nil, fmt.Errorf("%w: say why the machine stays", ErrBadInput)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	r, err := waitingRemoval(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if by.ID == "" || by.ID == r.RequestedByID {
		return nil, fmt.Errorf("%w: someone other than the person who asked has to decide this", ErrConflict)
	}
	status, outcome := "refused", ""
	var gone *Asset
	if approve {
		status = "approved"
		if gone, outcome, err = s.takeOut(ctx, tx, r.AssetTag); err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query(ctx, `
		UPDATE mes_machine_removals SET status = $2, outcome = $3, decided_by = $4, decided_at = NOW(), decision_note = $5
		WHERE id = $1 RETURNING `+removalColumns, id, status, outcome, by.Name, note)
	if err != nil {
		return nil, err
	}
	done, err := pgx.CollectExactlyOneRow(rows, scanRemoval)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	// After the commit, so nobody acts on a removal that did not happen.
	switch outcome {
	case "deleted":
		s.publishAsset(ctx, events.TypeAssetDeleted, gone)
	case "retired":
		gone.Status = "retired"
		s.publishAsset(ctx, events.TypeAssetUpdated, gone)
	}
	if r.RequestedByID != "" {
		title, message := "Machine removed: "+r.AssetTag, fmt.Sprintf("%s approved removing %s.", by.Name, r.MachineName)
		if !approve {
			title, message = "Machine stays: "+r.AssetTag, fmt.Sprintf("%s refused to remove %s: %s", by.Name, r.MachineName, note)
		}
		s.Notify(ctx, Notice{Recipient: r.RequestedByID, Title: title, Message: message, Key: r.AssetTag})
	}
	return &done, nil
}

// takeOut retires the machine, or deletes it when nothing was recorded on it.
func (s *Store) takeOut(ctx context.Context, tx pgx.Tx, tag string) (*Asset, string, error) {
	// Held until the commit, so nothing is recorded on it meanwhile.
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM mes_assets WHERE tag = $1 FOR UPDATE`, tag).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	if err := s.removable(ctx, tx, tag); err != nil {
		return nil, "", err
	}
	m, err := s.GetAssetByTag(ctx, tag)
	if err != nil {
		return nil, "", err
	}
	holding, err := assetHistory(ctx, tx, tag)
	if err != nil {
		return nil, "", err
	}
	// Finance's asset still points at a linked machine, so that one is kept.
	if len(holding) == 0 && m.FinanceAssetRef == nil {
		_, err = tx.Exec(ctx, `DELETE FROM mes_assets WHERE id = $1`, id)
		return m, "deleted", err
	}
	_, err = tx.Exec(ctx, `UPDATE mes_assets SET status = 'retired', updated_at = NOW() WHERE id = $1`, id)
	return m, "retired", err
}

// RetiredMachines are the tags no servicing falls due on.
func (s *Store) RetiredMachines(ctx context.Context) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT tag FROM mes_assets WHERE status = 'retired'`)
	if err != nil {
		return nil, err
	}
	tags, err := pgx.CollectRows(rows, pgx.RowTo[string])
	out := map[string]bool{}
	for _, t := range tags {
		out[t] = true
	}
	return out, err
}

// WithdrawMachineRemoval takes back a request nobody has decided.
func (s *Store) WithdrawMachineRemoval(ctx context.Context, id uuid.UUID, by Person) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := waitingRemoval(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE mes_machine_removals SET status = 'withdrawn', decided_by = $2, decided_at = NOW() WHERE id = $1`, id, by.Name); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
