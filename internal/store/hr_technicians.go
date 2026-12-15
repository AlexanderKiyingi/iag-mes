package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// HRPerson is one person as HR describes them, in an erp.employee.* event or a
// /department-roster row. The two carry the same field names.
type HRPerson struct {
	EmployeeNo     string
	FirstName      string
	LastName       string
	JobTitle       string
	Status         string
	EmploymentType string
	DepartmentCode string
	PlantCode      string
	UserID         string
}

// ParseHRPerson reads an event payload or a roster row.
func ParseHRPerson(m map[string]any) HRPerson {
	s := func(k string) string {
		v, _ := m[k].(string)
		return strings.TrimSpace(v)
	}
	return HRPerson{
		EmployeeNo: s("employee_no"), FirstName: s("first_name"), LastName: s("last_name"),
		JobTitle: s("job_title"), Status: s("status"), EmploymentType: s("employment_type"),
		DepartmentCode: s("department_code"), PlantCode: s("plant_code"), UserID: s("user_id"),
	}
}

// hrStillWorking follows iag-production's operator projection: active,
// probation and on-leave people stay on the list; terminated and suspended
// people come off it.
func hrStillWorking(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "active", "probation", "on_leave":
		return true
	}
	return false
}

func inDepartments(code string, departments []string) bool {
	code = strings.ToUpper(strings.TrimSpace(code))
	for _, d := range departments {
		if code != "" && strings.ToUpper(strings.TrimSpace(d)) == code {
			return true
		}
	}
	return false
}

// ProjectHRTechnician applies one HR person to the technician list.
//
// Someone in one of the maintenance departments is upserted, active while
// still working, unless maintenance took them off the team. Someone outside
// them is kept in step if maintenance claimed them, and otherwise only
// deactivated if MES already lists them; nobody is ever deleted. Returns
// whether a technician row was written.
func (s *Store) ProjectHRTechnician(ctx context.Context, p HRPerson, departments []string) (bool, error) {
	no := strings.TrimSpace(p.EmployeeNo)
	if no == "" {
		return false, nil
	}
	f := hrFields(p)
	if !inDepartments(p.DepartmentCode, departments) {
		// Someone maintenance claimed stays a technician in any department:
		// HR's name, title and status still flow in, and leaving the company
		// still takes them off. Anyone else outside the departments is only
		// deactivated if MES lists them (they moved out of maintenance).
		tag, err := s.pool.Exec(ctx, `
			UPDATE mes_technicians SET
				user_id = CASE WHEN claimed_at IS NOT NULL THEN $2 ELSE user_id END,
				name = CASE WHEN claimed_at IS NOT NULL THEN $3 ELSE name END,
				role = CASE WHEN claimed_at IS NOT NULL THEN $4 ELSE role END,
				plant_code = CASE WHEN claimed_at IS NOT NULL THEN $5 ELSE plant_code END,
				active = CASE WHEN claimed_at IS NOT NULL THEN $6 ELSE false END,
				employment_type = CASE WHEN claimed_at IS NOT NULL THEN $7 ELSE employment_type END,
				department_code = $8, updated_at = NOW()
			WHERE hr_employee_no = $1 AND (active OR claimed_at IS NOT NULL)`,
			no, f.userID, f.name, f.role, f.plant, f.working, f.employment, f.department)
		return err == nil && tag.RowsAffected() > 0, err
	}
	// In a maintenance department: added automatically, unless maintenance
	// took them off the team (released_at), which the sync never undoes.
	_, err := s.pool.Exec(ctx, `
		INSERT INTO mes_technicians (hr_employee_no, user_id, name, role, plant_code, active, employment_type, department_code)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (hr_employee_no) WHERE hr_employee_no IS NOT NULL DO UPDATE SET
			user_id = EXCLUDED.user_id, name = EXCLUDED.name, role = EXCLUDED.role,
			plant_code = EXCLUDED.plant_code,
			active = EXCLUDED.active AND mes_technicians.released_at IS NULL,
			employment_type = EXCLUDED.employment_type, department_code = EXCLUDED.department_code,
			updated_at = NOW()`,
		no, f.userID, f.name, f.role, f.plant, f.working, f.employment, f.department)
	return err == nil, err
}

// hrRowFields is one HR person as mes_technicians columns.
type hrRowFields struct {
	name, role, employment, department string
	userID                             *uuid.UUID
	plant                              *string
	working                            bool
}

func hrFields(p HRPerson) hrRowFields {
	f := hrRowFields{
		name:       strings.TrimSpace(p.FirstName + " " + p.LastName),
		role:       strings.TrimSpace(p.JobTitle),
		employment: strings.TrimSpace(p.EmploymentType),
		department: strings.ToUpper(strings.TrimSpace(p.DepartmentCode)),
		working:    hrStillWorking(p.Status),
	}
	if f.name == "" {
		f.name = strings.TrimSpace(p.EmployeeNo)
	}
	if id, err := uuid.Parse(p.UserID); err == nil {
		f.userID = &id
	}
	if v := strings.TrimSpace(p.PlantCode); v != "" {
		f.plant = &v
	}
	return f
}

// ClaimTechnician adds an HR employee to the maintenance team by hand, from
// any department. Claiming someone taken off the team brings them back. The
// person is HR's: name, title and status come from p, never typed here.
func (s *Store) ClaimTechnician(ctx context.Context, p HRPerson, actor string) (*Technician, error) {
	no := strings.TrimSpace(p.EmployeeNo)
	if no == "" {
		return nil, fmt.Errorf("%w: employee_no is required", ErrBadInput)
	}
	if !hrStillWorking(p.Status) {
		return nil, fmt.Errorf("%w: %s is not working (HR status %q), so cannot join the team", ErrConflict, no, p.Status)
	}
	f := hrFields(p)
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		INSERT INTO mes_technicians (hr_employee_no, user_id, name, role, plant_code, active, employment_type, department_code, claimed_at, claimed_by)
		VALUES ($1, $2, $3, $4, $5, true, $6, $7, NOW(), $8)
		ON CONFLICT (hr_employee_no) WHERE hr_employee_no IS NOT NULL DO UPDATE SET
			user_id = EXCLUDED.user_id, name = EXCLUDED.name, role = EXCLUDED.role,
			plant_code = EXCLUDED.plant_code, active = true,
			employment_type = EXCLUDED.employment_type, department_code = EXCLUDED.department_code,
			claimed_at = NOW(), claimed_by = EXCLUDED.claimed_by,
			released_at = NULL, released_by = '', updated_at = NOW()
		RETURNING id`,
		no, f.userID, f.name, f.role, f.plant, f.employment, f.department, strings.TrimSpace(actor)).Scan(&id)
	if err != nil {
		return nil, err
	}
	return s.technicianByID(ctx, id)
}

// ReleaseTechnician takes someone off the maintenance team. They are set
// inactive, never deleted, so their work orders keep the name, and the
// department sync will not add them back until they are claimed again.
func (s *Store) ReleaseTechnician(ctx context.Context, id uuid.UUID, actor string) (*Technician, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE mes_technicians SET active = false, claimed_at = NULL, claimed_by = '',
			released_at = NOW(), released_by = $2, updated_at = NOW()
		WHERE id = $1`, id, strings.TrimSpace(actor))
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return s.technicianByID(ctx, id)
}

// SyncTechniciansFromHR applies a complete walk of HR's roster for the
// maintenance departments, then deactivates HR-linked technicians the walk
// did not return (moved to another department), except people maintenance
// claimed by hand, who belong to the team whatever their department. Call it only with a full
// roster: a partial one would deactivate people wrongly.
func (s *Store) SyncTechniciansFromHR(ctx context.Context, roster []HRPerson, departments []string) (written, deactivated int, err error) {
	seen := make([]string, 0, len(roster))
	for _, p := range roster {
		ok, err := s.ProjectHRTechnician(ctx, p, departments)
		if err != nil {
			return written, 0, err
		}
		if ok {
			written++
		}
		seen = append(seen, p.EmployeeNo)
	}
	// An empty roster is far more likely a wrong department code or an HR
	// outage than everyone leaving at once: never empty the list on it.
	if len(roster) == 0 {
		return written, 0, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE mes_technicians SET active = false, updated_at = NOW()
		WHERE hr_employee_no IS NOT NULL AND active AND claimed_at IS NULL
		  AND NOT (hr_employee_no = ANY($1))`, seen)
	if err != nil {
		return written, 0, err
	}
	return written, int(tag.RowsAffected()), nil
}
