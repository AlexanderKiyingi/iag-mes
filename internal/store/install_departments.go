package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Department is one of Stores' departments.
type Department struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// Is says whether raw, as written on a hand-over, means this department.
func (d Department) Is(raw string) bool {
	raw = strings.TrimSpace(raw)
	return raw != "" && (strings.EqualFold(raw, strings.TrimSpace(d.Code)) || strings.EqualFold(raw, strings.TrimSpace(d.Name)))
}

// InstallDepartments are the departments that install the machines Stores
// hands them.
type InstallDepartments struct {
	Departments []Department
	// Saved is false while the deployment's list still applies.
	Saved     bool
	UpdatedBy string
	UpdatedAt *time.Time
}

// SetDefaultInstallDepartments gives the list used until Settings saves one
// (MACHINES_FROM_STORES_DEPARTMENTS): codes or names.
func (s *Store) SetDefaultInstallDepartments(list []string) { s.installDepartments = list }

// GetInstallDepartments reads the list in force.
func (s *Store) GetInstallDepartments(ctx context.Context) (InstallDepartments, error) {
	var (
		out InstallDepartments
		raw []byte
	)
	err := s.pool.QueryRow(ctx, `SELECT departments, updated_by, updated_at FROM mes_install_departments WHERE id`).
		Scan(&raw, &out.UpdatedBy, &out.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		out.Departments = []Department{}
		for _, d := range s.installDepartments {
			out.Departments = append(out.Departments, Department{Code: d, Name: d})
		}
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Saved = true
	return out, json.Unmarshal(raw, &out.Departments)
}

// SetInstallDepartments saves the list. None turns the step off.
func (s *Store) SetInstallDepartments(ctx context.Context, list []Department, by string) error {
	if list == nil {
		list = []Department{}
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO mes_install_departments (id, departments, updated_by, updated_at) VALUES (TRUE, $1, $2, NOW())
		ON CONFLICT (id) DO UPDATE SET departments = EXCLUDED.departments, updated_by = EXCLUDED.updated_by, updated_at = NOW()`, raw, by)
	return err
}
