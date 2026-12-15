package store

import (
	"testing"

	"github.com/google/uuid"
)

// Maintenance claims technicians from HR (any department) alongside the
// automatic MAINT department; taking someone off the team sticks.
func TestClaimAndReleaseTechnicians(t *testing.T) {
	s, ctx := assetDeletePool(t)
	depts := []string{"MAINT"}
	no := func(tag string) string { return "CL-" + tag + "-" + uuid.NewString()[:8] }
	find := func(empNo string) *Technician {
		t.Helper()
		all, err := s.ListTechnicians(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		for i := range all {
			if all[i].HREmployeeNo != nil && *all[i].HREmployeeNo == empNo {
				return &all[i]
			}
		}
		return nil
	}

	// Someone from Production, claimed by hand.
	elec := HRPerson{EmployeeNo: no("ELEC"), FirstName: "Grace", LastName: "Namu", JobTitle: "Electrician", Status: "active", DepartmentCode: "PROD"}
	claimed, err := s.ClaimTechnician(ctx, elec, "supervisor")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if !claimed.Active || claimed.ClaimedAt == nil || claimed.ClaimedBy != "supervisor" || claimed.Name != "Grace Namu" {
		t.Fatalf("claimed = %+v", claimed)
	}

	// HR renames her: the event updates the claimed row and keeps her on.
	elec.LastName = "Namutebi"
	if _, err := s.ProjectHRTechnician(ctx, elec, depts); err != nil {
		t.Fatal(err)
	}
	if got := find(elec.EmployeeNo); got == nil || !got.Active || got.Name != "Grace Namutebi" {
		t.Fatalf("after HR update = %+v", got)
	}

	// A full MAINT sync that doesn't list her doesn't take her off.
	if _, _, err := s.SyncTechniciansFromHR(ctx, []HRPerson{{EmployeeNo: no("OTHER"), FirstName: "A", LastName: "B", Status: "active", DepartmentCode: "MAINT"}}, depts); err != nil {
		t.Fatal(err)
	}
	if got := find(elec.EmployeeNo); got == nil || !got.Active {
		t.Fatalf("claimed technician dropped by the department sync: %+v", got)
	}

	// Leaving the company still takes her off.
	elec.Status = "terminated"
	if _, err := s.ProjectHRTechnician(ctx, elec, depts); err != nil {
		t.Fatal(err)
	}
	if got := find(elec.EmployeeNo); got == nil || got.Active {
		t.Fatalf("terminated claimed technician still active: %+v", got)
	}

	// A leaver cannot be claimed.
	if _, err := s.ClaimTechnician(ctx, elec, "supervisor"); err == nil {
		t.Fatal("claimed a terminated employee")
	}

	// A MAINT person is added automatically; taken off the team, the
	// department sync and HR events don't put them back; claiming does.
	fitter := HRPerson{EmployeeNo: no("FIT"), FirstName: "Paul", LastName: "Ouma", Status: "active", DepartmentCode: "MAINT"}
	if _, err := s.ProjectHRTechnician(ctx, fitter, depts); err != nil {
		t.Fatal(err)
	}
	auto := find(fitter.EmployeeNo)
	if auto == nil || !auto.Active || auto.ClaimedAt != nil {
		t.Fatalf("auto-added = %+v", auto)
	}
	released, err := s.ReleaseTechnician(ctx, auto.ID, "supervisor")
	if err != nil || released.Active || released.ReleasedAt == nil {
		t.Fatalf("release = %+v, %v", released, err)
	}
	if _, _, err := s.SyncTechniciansFromHR(ctx, []HRPerson{fitter}, depts); err != nil {
		t.Fatal(err)
	}
	if got := find(fitter.EmployeeNo); got == nil || got.Active {
		t.Fatalf("department sync put a released technician back: %+v", got)
	}
	back, err := s.ClaimTechnician(ctx, fitter, "supervisor")
	if err != nil || !back.Active || back.ReleasedAt != nil || back.ID != auto.ID {
		t.Fatalf("re-claim = %+v, %v (want the same row, active)", back, err)
	}

	if _, err := s.ReleaseTechnician(ctx, uuid.New(), "x"); err != ErrNotFound {
		t.Fatalf("release unknown: %v, want ErrNotFound", err)
	}
}
