package store

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Scheduling and production orders moved to iag-production with the runs
// (008–011 there). MES keeps the technician roster and the shift timetable
// per plant.

type Technician struct {
	ID        uuid.UUID  `json:"id"`
	UserID    *uuid.UUID `json:"user_id,omitempty"`
	Name      string     `json:"name"`
	Role      string     `json:"role"`
	PlantCode *string    `json:"plant_code,omitempty"`
	Active    bool       `json:"active"`
	// From HR (016): the employee number, employment type (consultants are
	// "contract") and department. Empty for rows that predate the HR link.
	HREmployeeNo   *string        `json:"hr_employee_no,omitempty"`
	EmploymentType string         `json:"employment_type,omitempty"`
	DepartmentCode string         `json:"department_code,omitempty"`
	Attrs          map[string]any `json:"attrs"`
	CreatedAt      time.Time      `json:"created_at"`
}

// ListTechnicians lists the technicians HR holds in the maintenance
// departments. includeInactive adds leavers and people who moved, for
// history (old work orders still name them).
func (s *Store) ListTechnicians(ctx context.Context, includeInactive bool) ([]Technician, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id, name, role, plant_code, active, hr_employee_no, employment_type, department_code, attrs, created_at
		FROM mes_technicians WHERE active OR $1 ORDER BY active DESC, name`, includeInactive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Technician
	for rows.Next() {
		var t Technician
		var attrs []byte
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.Role, &t.PlantCode, &t.Active, &t.HREmployeeNo, &t.EmploymentType, &t.DepartmentCode, &attrs, &t.CreatedAt); err != nil {
			return nil, err
		}
		t.Attrs = scanAttrs(attrs)
		out = append(out, t)
	}
	return out, rows.Err()
}
