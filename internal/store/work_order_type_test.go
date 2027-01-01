package store

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// The Production app reads its old batch records (wo_type "production")
// without pulling every maintenance job, and a maintenance list is unchanged.
func TestListWorkOrdersOfType(t *testing.T) {
	s, ctx := assetDeletePool(t)
	tag := newMachine(t, s, ctx)
	mark := "WT-" + uuid.NewString()[:8]
	for _, typ := range []string{"Production", "breakdown"} {
		if _, err := s.CreateWorkOrder(ctx, WorkOrder{
			Num: mark + "-" + typ, Title: mark, AssetTag: tag, WOType: typ, Priority: "medium", Status: "open",
		}); err != nil {
			t.Fatalf("create %s: %v", typ, err)
		}
	}

	seen := func(items []WorkOrder) map[string]bool {
		out := map[string]bool{}
		for _, w := range items {
			if strings.HasPrefix(w.Num, mark) {
				out[w.WOType] = true
			}
		}
		return out
	}

	prod, err := s.ListWorkOrdersOfType(ctx, "", "production", 200, 0)
	if err != nil {
		t.Fatalf("list production: %v", err)
	}
	for _, w := range prod {
		if !IsProductionWorkOrderType(w.WOType) {
			t.Fatalf("wo_type=production listed %s (%s)", w.Num, w.WOType)
		}
	}
	if got := seen(prod); !got["Production"] || got["breakdown"] {
		t.Fatalf("production filter saw %v", got)
	}

	all, err := s.ListWorkOrders(ctx, "", 200)
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if got := seen(all); !got["Production"] || !got["breakdown"] {
		t.Fatalf("unfiltered list saw %v", got)
	}

	open, err := s.ListWorkOrdersOfType(ctx, "open", "breakdown", 200, 0)
	if err != nil {
		t.Fatalf("list open breakdown: %v", err)
	}
	if got := seen(open); got["Production"] || !got["breakdown"] {
		t.Fatalf("status+type filter saw %v", got)
	}
}
