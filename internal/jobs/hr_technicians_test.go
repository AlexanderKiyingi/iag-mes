package jobs

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/google/uuid"

	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/store"
)

// fakeHR serves a roster in pages, like HR's /department-roster.
type fakeHR struct {
	rows  []map[string]any
	calls int
	fail  bool
}

func (f *fakeHR) ListDepartmentRoster(_ context.Context, _ []string, limit, offset int) ([]map[string]any, error) {
	f.calls++
	if f.fail {
		return nil, fmt.Errorf("HR down")
	}
	if offset >= len(f.rows) {
		return nil, nil
	}
	end := offset + limit
	if end > len(f.rows) {
		end = len(f.rows)
	}
	return f.rows[offset:end], nil
}

type tech struct {
	name, role, dept, employment string
	active                       bool
}

func techByNo(t *testing.T, st *store.Store, ctx context.Context, no string) (tech, bool) {
	t.Helper()
	list, err := st.ListTechnicians(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		if x.HREmployeeNo != nil && *x.HREmployeeNo == no {
			return tech{x.Name, x.Role, x.DepartmentCode, x.EmploymentType, x.Active}, true
		}
	}
	return tech{}, false
}

// Technicians are HR's maintenance people: created, updated, moved out,
// terminated and caught up from the roster, never duplicated and never
// deleted.
func TestTechniciansFromHR(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	depts := []string{"MAINT"}
	p := uuid.NewString()[:6]
	tech1, cons, mover := "T-"+p+"-1", "T-"+p+"-2", "T-"+p+"-3"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM mes_technicians WHERE hr_employee_no LIKE $1`, "T-"+p+"-%")
	})

	event := func(no, first, title, status, dept, emp string) store.HRPerson {
		return store.ParseHRPerson(map[string]any{"employee_no": no, "first_name": first, "last_name": "Okello",
			"job_title": title, "status": status, "department_code": dept, "employment_type": emp})
	}

	// Created from events; someone in production is ignored.
	for _, e := range []store.HRPerson{
		event(tech1, "Amos", "Fitter", "active", "maint", "permanent"),
		event(cons, "Ruth", "Electrical consultant", "active", "MAINT", "contract"),
		event(mover, "Paul", "Welder", "probation", "MAINT", "casual"),
		event("T-"+p+"-9", "Zed", "Operator", "active", "PROD", "permanent"),
	} {
		if _, err := st.ProjectHRTechnician(ctx, e, depts); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := techByNo(t, st, ctx, tech1); got != (tech{"Amos Okello", "Fitter", "MAINT", "permanent", true}) {
		t.Errorf("tech1 = %+v", got)
	}
	if got, _ := techByNo(t, st, ctx, cons); got.employment != "contract" || !got.active {
		t.Errorf("consultant = %+v", got)
	}
	if _, ok := techByNo(t, st, ctx, "T-"+p+"-9"); ok {
		t.Error("a production employee became a technician")
	}

	// Updated in place, not duplicated.
	if _, err := st.ProjectHRTechnician(ctx, event(tech1, "Amos", "Senior fitter", "active", "MAINT", "permanent"), depts); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM mes_technicians WHERE hr_employee_no = $1`, tech1).Scan(&n)
	if got, _ := techByNo(t, st, ctx, tech1); n != 1 || got.role != "Senior fitter" {
		t.Errorf("after update: %d rows, %+v", n, got)
	}

	// Terminated: inactive, still listed for history.
	if _, err := st.ProjectHRTechnician(ctx, event(cons, "Ruth", "Electrical consultant", "terminated", "MAINT", "contract"), depts); err != nil {
		t.Fatal(err)
	}
	if got, ok := techByNo(t, st, ctx, cons); !ok || got.active {
		t.Errorf("terminated consultant = %+v (present %v), want inactive", got, ok)
	}
	active, _ := st.ListTechnicians(ctx, false)
	for _, x := range active {
		if x.HREmployeeNo != nil && *x.HREmployeeNo == cons {
			t.Error("terminated consultant is on the active list")
		}
	}

	// Catch-up: the roster no longer has the mover (moved to PROD; HR's
	// MAINT roster doesn't return them) and brings the consultant back.
	hr := &fakeHR{rows: []map[string]any{
		{"employee_no": tech1, "first_name": "Amos", "last_name": "Okello", "job_title": "Senior fitter", "status": "active", "department_code": "MAINT"},
		{"employee_no": cons, "first_name": "Ruth", "last_name": "Okello", "job_title": "Electrical consultant", "status": "active", "department_code": "MAINT", "employment_type": "contract"},
	}}
	if _, _, err := SyncTechniciansFromHR(ctx, st, hr, depts); err != nil {
		t.Fatal(err)
	}
	if got, _ := techByNo(t, st, ctx, mover); got.active {
		t.Error("someone no longer on HR's maintenance roster is still active")
	}
	if got, _ := techByNo(t, st, ctx, cons); !got.active {
		t.Error("re-hired consultant not reactivated by the roster")
	}

	// HR down, or an empty roster, never empties the list.
	if _, _, err := SyncTechniciansFromHR(ctx, st, &fakeHR{fail: true}, depts); err == nil {
		t.Error("a failed HR page should be an error")
	}
	if _, _, err := SyncTechniciansFromHR(ctx, st, &fakeHR{}, depts); err != nil {
		t.Fatal(err)
	}
	if got, _ := techByNo(t, st, ctx, tech1); !got.active {
		t.Error("an empty roster deactivated everyone")
	}
}
