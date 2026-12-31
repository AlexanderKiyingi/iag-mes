package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"iag-mes/backend/internal/events"
)

// MachineType is one entry of the list a machine's type is picked from.
type MachineType struct {
	Name   string `json:"name"`
	Active bool   `json:"active"`
	// Machines counts the machines of this type.
	Machines int `json:"machines"`
}

type MachineTypeInput struct {
	Name   *string `json:"name"`
	Active *bool   `json:"active"`
}

func (s *Store) ListMachineTypes(ctx context.Context) ([]MachineType, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.name, t.active, (SELECT COUNT(*)::int FROM mes_assets a WHERE lower(btrim(a.category)) = lower(t.name))
		FROM mes_machine_types t ORDER BY lower(t.name) = 'other', lower(t.name)`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[MachineType])
}

// SaveMachineType adds a type when was is empty, and otherwise renames it or
// switches it on or off. A rename reaches the machines and the maintenance
// templates of that type, since both hold the name.
func (s *Store) SaveMachineType(ctx context.Context, was string, in MachineTypeInput) error {
	name := ""
	if in.Name != nil {
		if name = strings.Join(strings.Fields(*in.Name), " "); name == "" {
			return fmt.Errorf("%w: give the type a name", ErrBadInput)
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var tags []string
	if was == "" {
		if name == "" {
			return fmt.Errorf("%w: give the type a name", ErrBadInput)
		}
		_, err = tx.Exec(ctx, `INSERT INTO mes_machine_types (name, active) VALUES ($1, COALESCE($2, TRUE))`, name, in.Active)
	} else {
		var id, old string
		err = tx.QueryRow(ctx, `SELECT id::text, name FROM mes_machine_types WHERE lower(name) = lower($1) FOR UPDATE`, was).Scan(&id, &old)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			UPDATE mes_machine_types SET name = COALESCE(NULLIF($2, ''), name), active = COALESCE($3, active), updated_at = NOW()
			WHERE id = $1`, id, name, in.Active)
		if err == nil && name != "" && name != old {
			rows, qerr := tx.Query(ctx, `
				UPDATE mes_assets SET category = $2, updated_at = NOW() WHERE lower(btrim(category)) = lower($1) RETURNING tag`, old, name)
			if qerr != nil {
				return qerr
			}
			if tags, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE mes_pm_templates SET asset_category = $2, updated_at = NOW() WHERE lower(btrim(asset_category)) = lower($1)`, old, name)
		}
	}
	if _, taken := DuplicateKey(err); taken {
		return fmt.Errorf("%w: there is already a type called %s", ErrConflict, name)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, tag := range tags {
		if a, err := s.GetAssetByTag(ctx, tag); err == nil {
			s.publishAsset(ctx, events.TypeAssetUpdated, a)
		}
	}
	return nil
}
