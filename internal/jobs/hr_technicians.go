package jobs

import (
	"context"
	"fmt"

	"iag-mes/backend/internal/store"
)

// RosterSource is the part of the HR client the sync needs.
type RosterSource interface {
	ListDepartmentRoster(ctx context.Context, departments []string, limit, offset int) ([]map[string]any, error)
}

// SyncTechniciansFromHR walks HR's whole roster for the maintenance
// departments and applies it. It catches up on people who existed before MES
// consumed HR's events, and on events it missed. A failed page aborts the run
// before anything is deactivated.
func SyncTechniciansFromHR(ctx context.Context, st *store.Store, hr RosterSource, departments []string) (written, deactivated int, err error) {
	if len(departments) == 0 {
		return 0, 0, nil
	}
	const page = 200
	var roster []store.HRPerson
	for offset := 0; ; offset += page {
		items, err := hr.ListDepartmentRoster(ctx, departments, page, offset)
		if err != nil {
			return 0, 0, fmt.Errorf("HR roster page at %d: %w", offset, err)
		}
		for _, m := range items {
			roster = append(roster, store.ParseHRPerson(m))
		}
		if len(items) < page {
			break
		}
	}
	return st.SyncTechniciansFromHR(ctx, roster, departments)
}
