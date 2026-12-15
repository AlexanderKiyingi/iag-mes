package store

import (
	"context"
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
// still working. Someone outside them (moved, or never there) is only
// deactivated if MES already lists them; nobody is ever deleted. Returns
// whether a technician row was written.
func (s *Store) ProjectHRTechnician(ctx context.Context, p HRPerson, departments []string) (bool, error) {
	no := strings.TrimSpace(p.EmployeeNo)
	if no == "" {
		return false, nil
	}
	if !inDepartments(p.DepartmentCode, departments) {
		tag, err := s.pool.Exec(ctx, `
			UPDATE mes_technicians SET active = false, department_code = $2, updated_at = NOW()
			WHERE hr_employee_no = $1 AND active`, no, strings.ToUpper(p.DepartmentCode))
		return err == nil && tag.RowsAffected() > 0, err
	}
	name := strings.TrimSpace(p.FirstName + " " + p.LastName)
	if name == "" {
		name = no
	}
	var userID *uuid.UUID
	if id, err := uuid.Parse(p.UserID); err == nil {
		userID = &id
	}
	var plant *string
	if v := strings.TrimSpace(p.PlantCode); v != "" {
		plant = &v
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO mes_technicians (hr_employee_no, user_id, name, role, plant_code, active, employment_type, department_code)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (hr_employee_no) WHERE hr_employee_no IS NOT NULL DO UPDATE SET
			user_id = EXCLUDED.user_id, name = EXCLUDED.name, role = EXCLUDED.role,
			plant_code = EXCLUDED.plant_code, active = EXCLUDED.active,
			employment_type = EXCLUDED.employment_type, department_code = EXCLUDED.department_code,
			updated_at = NOW()`,
		no, userID, name, strings.TrimSpace(p.JobTitle), plant, hrStillWorking(p.Status),
		strings.TrimSpace(p.EmploymentType), strings.ToUpper(strings.TrimSpace(p.DepartmentCode)))
	return err == nil, err
}

// SyncTechniciansFromHR applies a complete walk of HR's roster for the
// maintenance departments, then deactivates HR-linked technicians the walk
// did not return (moved to another department). Call it only with a full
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
		WHERE hr_employee_no IS NOT NULL AND active AND NOT (hr_employee_no = ANY($1))`, seen)
	if err != nil {
		return written, 0, err
	}
	return written, int(tag.RowsAffected()), nil
}
