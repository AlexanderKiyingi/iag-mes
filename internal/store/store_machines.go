package store

// Machines Stores has handed over: the step between a machine leaving the
// store and Maintenance registering it. The machine itself is not created
// here, because nobody has said yet which shop floor it stands on. Registering
// it (POST /assets) takes it off this list.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// StoreMachine is a machine waiting to be installed.
type StoreMachine struct {
	Tag          string    `json:"tag"`
	Name         string    `json:"name"`
	SKU          string    `json:"sku"`
	SerialNo     string    `json:"serial_no"`
	Department   string    `json:"department"`
	Custodian    string    `json:"custodian"`
	HandedOverAt time.Time `json:"handed_over_at"`
}

func dataText(data map[string]any, key string) string {
	v, _ := data[key].(string)
	return strings.TrimSpace(v)
}

// StoreMachineOut takes warehouse.asset.checked_out. Only assets received as
// fixed assets, handed to an installing department, are machines to install: a
// department is also lent drills and laptops. No departments means the step is
// not in use.
func (s *Store) StoreMachineOut(ctx context.Context, data map[string]any, at time.Time) error {
	tag, dept := dataText(data, "asset_tag"), dataText(data, "to_department")
	fixed, _ := data["fixed_asset"].(bool)
	if tag == "" || !fixed {
		return nil
	}
	install, err := s.GetInstallDepartments(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(install.Departments, func(d Department) bool { return d.Is(dept) }) {
		return nil
	}
	name := dataText(data, "item_name")
	if name == "" {
		name = tag
	}
	done, err := s.pool.Exec(ctx, `
		INSERT INTO mes_store_machines (tag, name, sku, serial_no, department, custodian, event_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (tag) DO UPDATE SET name = EXCLUDED.name, sku = EXCLUDED.sku, serial_no = EXCLUDED.serial_no,
			department = EXCLUDED.department, custodian = EXCLUDED.custodian, event_at = EXCLUDED.event_at, returned_at = NULL
		WHERE mes_store_machines.event_at < EXCLUDED.event_at`,
		tag, name, dataText(data, "sku"), dataText(data, "serial_no"), dept, dataText(data, "custodian"), at)
	if err != nil || done.RowsAffected() == 0 {
		return err
	}
	if m, err := s.storeMachine(ctx, tag); err != nil || m == nil {
		return err
	}
	s.Notify(ctx, Notice{
		Audience: AudienceAssignments,
		Title:    name + " is here to install",
		Message:  fmt.Sprintf("Stores handed over %s (%s) to %s. Open Assets and choose its shop floor to start the installation.", name, tag, dept),
		Key:      tag,
	})
	return nil
}

// StoreMachineBack takes warehouse.asset.checked_in and warehouse.asset.disposed:
// the machine is not waiting here any more. A tag not seen yet is kept too, so
// that an older hand-over arriving late does not bring it back.
func (s *Store) StoreMachineBack(ctx context.Context, data map[string]any, at time.Time) error {
	tag := dataText(data, "asset_tag")
	if tag == "" {
		return nil
	}
	if install, err := s.GetInstallDepartments(ctx); err != nil || len(install.Departments) == 0 {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO mes_store_machines (tag, event_at, returned_at) VALUES ($1, $2, $2)
		ON CONFLICT (tag) DO UPDATE SET event_at = EXCLUDED.event_at, returned_at = EXCLUDED.returned_at
		WHERE mes_store_machines.event_at < EXCLUDED.event_at`, tag, at)
	return err
}

const waitingStoreMachines = `
	SELECT m.tag, m.name, m.sku, m.serial_no, m.department, m.custodian, m.event_at
	FROM mes_store_machines m
	WHERE m.returned_at IS NULL AND m.dismissed_at IS NULL
	  AND NOT EXISTS (SELECT 1 FROM mes_assets a WHERE a.tag = m.tag OR a.finance_asset_ref = m.tag)`

// StoreMachines lists the machines waiting to be installed, longest first.
func (s *Store) StoreMachines(ctx context.Context) ([]StoreMachine, error) {
	rows, err := s.pool.Query(ctx, waitingStoreMachines+` ORDER BY m.event_at, m.tag LIMIT 200`)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[StoreMachine])
	if out == nil {
		out = []StoreMachine{}
	}
	return out, err
}

// storeMachine is one waiting machine, or nil.
func (s *Store) storeMachine(ctx context.Context, tag string) (*StoreMachine, error) {
	rows, err := s.pool.Query(ctx, waitingStoreMachines+` AND m.tag = $1`, tag)
	if err != nil {
		return nil, err
	}
	m, err := pgx.CollectOneRow(rows, pgx.RowToStructByPos[StoreMachine])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &m, err
}

// DismissStoreMachine takes something off the list that is not a machine to
// install. The reason is kept with who gave it.
func (s *Store) DismissStoreMachine(ctx context.Context, tag, reason, actor string) error {
	if reason = strings.TrimSpace(reason); reason == "" {
		return fmt.Errorf("%w: say why %s is not a machine to install", ErrBadInput, tag)
	}
	m, err := s.storeMachine(ctx, tag)
	if err != nil {
		return err
	}
	if m == nil {
		return ErrNotFound
	}
	_, err = s.pool.Exec(ctx, `
		UPDATE mes_store_machines SET dismissed_at = NOW(), dismissed_by = $2, dismiss_reason = $3
		WHERE tag = $1 AND dismissed_at IS NULL`, tag, actor, reason)
	return err
}
