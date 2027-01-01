package store

// Finance claims: linking a machine that is already registered to the fixed
// asset it is. Maintenance suggests, Finance confirms or refuses. The machine
// keeps its own tag, so nothing that names it by tag changes.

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

// FinanceClaim is the last suggestion made for a machine.
type FinanceClaim struct {
	AssetRef    string     `json:"asset_ref"`
	AssetName   string     `json:"asset_name"`
	Status      string     `json:"status"`
	SuggestedBy string     `json:"suggested_by"`
	SuggestedAt time.Time  `json:"suggested_at"`
	DecidedBy   string     `json:"decided_by,omitempty"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
	Reason      string     `json:"reason,omitempty"`
}

// UnlinkedMachine is a machine Finance has no asset for, as Finance sees it.
// ID and Claim are set while a suggestion waits.
type UnlinkedMachine struct {
	ID       *uuid.UUID    `json:"id,omitempty"`
	Tag      string        `json:"tag"`
	Name     string        `json:"name"`
	Category string        `json:"category"`
	Factory  string        `json:"factory"`
	Floor    string        `json:"floor"`
	SerialNo string        `json:"serial_no"`
	Claim    *FinanceClaim `json:"claim,omitempty"`
}

// attachClaims gives each unlinked machine its last suggestion. A withdrawn one
// says nothing, so it is left out.
func (s *Store) attachClaims(ctx context.Context, assets []Asset) error {
	ids := []uuid.UUID{}
	at := map[uuid.UUID]int{}
	for i := range assets {
		if assets[i].FinanceAssetRef == nil {
			ids = append(ids, assets[i].ID)
			at[assets[i].ID] = i
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (machine_id) machine_id, asset_ref, asset_name, status, suggested_by, suggested_at,
		       decided_by, decided_at, reason
		FROM mes_finance_claims WHERE machine_id = ANY($1)
		ORDER BY machine_id, suggested_at DESC`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var c FinanceClaim
		if err := rows.Scan(&id, &c.AssetRef, &c.AssetName, &c.Status, &c.SuggestedBy, &c.SuggestedAt, &c.DecidedBy, &c.DecidedAt, &c.Reason); err != nil {
			return err
		}
		if c.Status == "waiting" || c.Status == "refused" {
			assets[at[id]].FinanceClaim = &c
		}
	}
	return rows.Err()
}

// refInUse refuses an asset that is another machine already: linked to it, or
// carrying the same tag.
func refInUse(ctx context.Context, tx pgx.Tx, ref string, machineID uuid.UUID) error {
	var other string
	err := tx.QueryRow(ctx, `
		SELECT tag FROM mes_assets WHERE id <> $1 AND (finance_asset_ref = $2 OR tag = $2) LIMIT 1`, machineID, ref).Scan(&other)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: asset %s is already machine %s", ErrConflict, ref, other)
}

// claimable locks a machine and refuses one that cannot take a Finance asset.
func claimable(ctx context.Context, tx pgx.Tx, where string, arg any) (id uuid.UUID, tag string, err error) {
	var status string
	var linked *string
	err = tx.QueryRow(ctx, `SELECT id, tag, status, finance_asset_ref FROM mes_assets WHERE `+where+` FOR UPDATE`, arg).
		Scan(&id, &tag, &status, &linked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return id, tag, ErrNotFound
	case err != nil:
		return id, tag, err
	case linked != nil:
		return id, tag, fmt.Errorf("%w: %s is already linked to Finance's asset %s", ErrConflict, tag, *linked)
	case status == "retired":
		return id, tag, fmt.Errorf("%w: %s is retired", ErrConflict, tag)
	}
	return id, tag, nil
}

// SuggestFinanceAsset records that a machine is Finance's asset ref. A
// suggestion already waiting for the machine is replaced.
func (s *Store) SuggestFinanceAsset(ctx context.Context, tag, ref, assetName, actor string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	id, _, err := claimable(ctx, tx, "tag = $1", tag)
	if err != nil {
		return err
	}
	if err := refInUse(ctx, tx, ref, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE mes_finance_claims SET status = 'withdrawn', decided_by = $2, decided_at = NOW()
		WHERE machine_id = $1 AND status = 'waiting'`, id, actor); err != nil {
		return err
	}
	done, err := tx.Exec(ctx, `
		INSERT INTO mes_finance_claims (machine_id, asset_ref, asset_name, suggested_by, suggested_at)
		VALUES ($1, $2, $3, $4, clock_timestamp())
		ON CONFLICT (asset_ref) WHERE status = 'waiting' DO NOTHING`, id, ref, assetName, actor)
	if err != nil {
		return err
	}
	if done.RowsAffected() == 0 {
		return fmt.Errorf("%w: asset %s is already suggested for another machine", ErrConflict, ref)
	}
	return tx.Commit(ctx)
}

// WithdrawFinanceAsset takes back a suggestion Finance has not answered.
func (s *Store) WithdrawFinanceAsset(ctx context.Context, tag, actor string) error {
	done, err := s.pool.Exec(ctx, `
		UPDATE mes_finance_claims c SET status = 'withdrawn', decided_by = $2, decided_at = NOW()
		FROM mes_assets a WHERE a.id = c.machine_id AND a.tag = $1 AND c.status = 'waiting'`, tag, actor)
	if err == nil && done.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// WaitingAssetRefs are the assets suggested for a machine other than tag.
func (s *Store) WaitingAssetRefs(ctx context.Context, tag string) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.asset_ref FROM mes_finance_claims c JOIN mes_assets a ON a.id = c.machine_id
		WHERE c.status = 'waiting' AND a.status <> 'retired' AND a.tag <> $1`, tag)
	if err != nil {
		return nil, err
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	out := map[string]bool{}
	for _, r := range refs {
		out[r] = true
	}
	return out, err
}

// UnlinkedMachines lists every machine in use that Finance has no asset for:
// the ones with a suggestion first, oldest first.
func (s *Store) UnlinkedMachines(ctx context.Context) ([]UnlinkedMachine, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, a.tag, a.name, a.category, p.name, sec.name, COALESCE(a.attrs->>'serialNumber', ''),
		       COALESCE(c.asset_ref, ''), COALESCE(c.asset_name, ''), COALESCE(c.suggested_by, ''), c.suggested_at
		FROM mes_assets a
		JOIN mes_sections sec ON sec.id = a.section_id
		JOIN mes_plants p ON p.id = sec.plant_id
		LEFT JOIN mes_finance_claims c ON c.machine_id = a.id AND c.status = 'waiting'
		WHERE a.finance_asset_ref IS NULL AND a.status <> 'retired'
		ORDER BY c.suggested_at NULLS LAST, a.tag`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UnlinkedMachine{}
	for rows.Next() {
		var m UnlinkedMachine
		c := FinanceClaim{Status: "waiting"}
		var at *time.Time
		if err := rows.Scan(&m.ID, &m.Tag, &m.Name, &m.Category, &m.Factory, &m.Floor, &m.SerialNo, &c.AssetRef, &c.AssetName, &c.SuggestedBy, &at); err != nil {
			return nil, err
		}
		if at != nil {
			c.SuggestedAt = *at
			m.Claim = &c
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// WaitingClaimRef is the asset a waiting suggestion names.
func (s *Store) WaitingClaimRef(ctx context.Context, id uuid.UUID) (string, error) {
	var ref, status string
	err := s.pool.QueryRow(ctx, `SELECT asset_ref, status FROM mes_finance_claims WHERE id = $1`, id).Scan(&ref, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err == nil && status != "waiting" {
		return "", alreadyAnswered(status)
	}
	return ref, err
}

func alreadyAnswered(status string) error {
	return fmt.Errorf("%w: this suggestion was already %s", ErrConflict, status)
}

// ConfirmFinanceClaim links the machine to the asset suggested for it. A
// machine already commissioned is announced, so an asset under construction
// becomes ready in Finance as it would have at commissioning.
func (s *Store) ConfirmFinanceClaim(ctx context.Context, id uuid.UUID, actor string) (*Asset, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// The machine first, then its claim: the order SuggestFinanceAsset takes.
	machineID, tag, err := claimable(ctx, tx, "id = (SELECT machine_id FROM mes_finance_claims WHERE id = $1)", id)
	if err != nil {
		return nil, err
	}
	var ref, status string
	if err := tx.QueryRow(ctx, `SELECT asset_ref, status FROM mes_finance_claims WHERE id = $1 FOR UPDATE`, id).Scan(&ref, &status); err != nil {
		return nil, err
	}
	if status != "waiting" {
		return nil, alreadyAnswered(status)
	}
	if err := refInUse(ctx, tx, ref, machineID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE mes_assets SET finance_asset_ref = $2, updated_at = NOW() WHERE id = $1`, machineID, ref); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE mes_finance_claims SET status = 'confirmed', decided_by = $2, decided_at = NOW() WHERE id = $1`, id, actor); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	m, err := s.GetAssetByTag(ctx, tag)
	if err != nil {
		return nil, err
	}
	// Stores lists the machine from this.
	s.publishAsset(ctx, events.TypeAssetUpdated, m)
	on, _ := m.Attrs["commissionedOn"].(string)
	if on = strings.TrimSpace(on); on != "" && s.bus != nil {
		job, _ := m.Attrs["commissioningWO"].(string)
		s.bus.Publish(ctx, events.TypeAssetCommissioned, map[string]any{
			"asset_tag":         m.Tag,
			"finance_asset_ref": ref,
			"commissioned_on":   on,
			"work_order_num":    job,
		}, m.Tag)
	}
	return m, nil
}

// RefuseFinanceClaim turns a suggestion down, with a reason Maintenance reads
// on the machine.
func (s *Store) RefuseFinanceClaim(ctx context.Context, id uuid.UUID, reason, actor string) error {
	if reason = strings.TrimSpace(reason); reason == "" {
		return fmt.Errorf("%w: say why this is not the asset", ErrBadInput)
	}
	if _, err := s.WaitingClaimRef(ctx, id); err != nil {
		return err
	}
	done, err := s.pool.Exec(ctx, `
		UPDATE mes_finance_claims SET status = 'refused', decided_by = $2, decided_at = NOW(), reason = $3
		WHERE id = $1 AND status = 'waiting'`, id, actor, reason)
	if err == nil && done.RowsAffected() == 0 {
		return alreadyAnswered("answered")
	}
	return err
}
