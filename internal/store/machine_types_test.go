package store

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"

	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/migrate"
)

func TestMachineTypes(t *testing.T) {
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
	s := New(pool)
	x := uuid.NewString()[:6]
	str := func(v string) *string { return &v }
	find := func(name string) *MachineType {
		t.Helper()
		all, err := s.ListMachineTypes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range all {
			if m.Name == name {
				return &m
			}
		}
		return nil
	}
	if find("Roaster") == nil {
		t.Fatal("the starting types are missing")
	}
	name := "Extractor " + x
	if err := s.SaveMachineType(ctx, "", MachineTypeInput{Name: str("  Extractor   " + x)}); err != nil {
		t.Fatal(err)
	}
	for _, again := range []string{name, "EXTRACTOR " + x} {
		if err := s.SaveMachineType(ctx, "", MachineTypeInput{Name: &again}); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s twice: %v", again, err)
		}
	}
	if err := s.SaveMachineType(ctx, "", MachineTypeInput{Name: str(" ")}); !errors.Is(err, ErrBadInput) {
		t.Fatalf("blank: %v", err)
	}

	if _, err := s.CreatePlant(ctx, Plant{Code: "mt-" + x, Name: "P"}); err != nil {
		t.Fatal(err)
	}
	sec, err := s.CreateSection(ctx, "mt-"+x, Section{Code: "f", Name: "F", LineType: "general"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAsset(ctx, sec.ID, Asset{Tag: "MT-" + x, Name: "M", Category: name, Criticality: "C"}); err != nil {
		t.Fatal(err)
	}
	if m := find(name); m == nil || m.Machines != 1 {
		t.Fatalf("count: %+v", m)
	}
	// A rename takes the machine with it; switching off leaves it alone.
	off := false
	if err := s.SaveMachineType(ctx, name, MachineTypeInput{Name: str("Distiller " + x), Active: &off}); err != nil {
		t.Fatal(err)
	}
	if m := find("Distiller " + x); m == nil || m.Active || m.Machines != 1 || find(name) != nil {
		t.Fatalf("renamed: %+v", m)
	}
	if a, err := s.GetAssetByTag(ctx, "MT-"+x); err != nil || a.Category != "Distiller "+x {
		t.Fatalf("machine kept the old name: %+v %v", a, err)
	}
	if err := s.SaveMachineType(ctx, "Distiller "+x, MachineTypeInput{Name: str("roaster")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("renamed onto another: %v", err)
	}
	if err := s.SaveMachineType(ctx, "no such "+x, MachineTypeInput{Active: &off}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
