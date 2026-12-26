package store

import (
	"testing"
	"time"
)

// An alert raised without a time is dated now, not year 1; a given time is kept.
func TestCreateAlertDatesItself(t *testing.T) {
	s, ctx := assetDeletePool(t)
	before := time.Now().Add(-time.Minute)
	a, err := s.CreateAlert(ctx, Alert{Severity: "info", Source: "test", Message: "no time given"})
	if err != nil {
		t.Fatal(err)
	}
	if a.OccurredAt.Before(before) || a.OccurredAt.After(time.Now().Add(time.Minute)) {
		t.Fatalf("dated %v, want now", a.OccurredAt)
	}
	given := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	b, err := s.CreateAlert(ctx, Alert{Severity: "info", Source: "test", Message: "time given", OccurredAt: given})
	if err != nil {
		t.Fatal(err)
	}
	if !b.OccurredAt.Equal(given) {
		t.Fatalf("dated %v, want %v", b.OccurredAt, given)
	}
}
