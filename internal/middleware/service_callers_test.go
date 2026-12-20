package middleware

import (
	"sync"
	"testing"
)

func resetServiceCallers() {
	serviceCallerOnce = sync.Once{}
	serviceCallerSet = nil
}

// An unset allow-list must never mean "any service": only the two named
// callers that read plants.
func TestServiceCallersDefaultIsNamedNotOpen(t *testing.T) {
	t.Setenv("MES_SERVICE_CALLERS", "")
	resetServiceCallers()
	t.Cleanup(resetServiceCallers)
	for id, want := range map[string]bool{
		"iag-production":      true,
		"iag-quality-control": true,
		"iag-fleet":           false,
		"":                    false,
	} {
		if got := serviceCallerAllowed(id); got != want {
			t.Errorf("serviceCallerAllowed(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestServiceCallersFromEnv(t *testing.T) {
	t.Setenv("MES_SERVICE_CALLERS", " iag-fleet , ")
	resetServiceCallers()
	t.Cleanup(resetServiceCallers)
	if !serviceCallerAllowed("iag-fleet") || serviceCallerAllowed("iag-production") {
		t.Fatal("an explicit MES_SERVICE_CALLERS replaces the default list")
	}
}
