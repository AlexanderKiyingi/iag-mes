package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Only a work order that never started can be deleted; a started, finished,
// cancelled or fault-linked one is cancelled (or kept) instead, because the
// warehouse issues parts against its number.
func TestDeleteWorkOrderOnlyBeforeWorkStarts(t *testing.T) {
	s, ctx := assetDeletePool(t)
	tag := newMachine(t, s, ctx)
	wo := func(status string, completed bool) string {
		t.Helper()
		num := "WO-" + uuid.NewString()[:8]
		q := `INSERT INTO mes_work_orders (num, title, asset_tag, status) VALUES ($1, 'T', $2, $3)`
		if completed {
			q = `INSERT INTO mes_work_orders (num, title, asset_tag, status, completed_at) VALUES ($1, 'T', $2, $3, NOW())`
		}
		if _, err := s.Pool().Exec(ctx, q, num, tag, status); err != nil {
			t.Fatalf("work order %s: %v", status, err)
		}
		return num
	}

	for _, status := range []string{"draft", "scheduled", "open"} {
		if err := s.DeleteWorkOrder(ctx, wo(status, false)); err != nil {
			t.Errorf("%s work order should delete: %v", status, err)
		}
	}

	for _, c := range []struct {
		status    string
		completed bool
		want      string
	}{
		{"in_progress", false, "in progress"},
		{"completed", true, "completed"},
		{"cancelled", false, "cancelled"},
		{"open", true, "completed before"},
	} {
		num := wo(c.status, c.completed)
		err := s.DeleteWorkOrder(ctx, num)
		if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s (completed=%v): err = %v, want a conflict mentioning %q", c.status, c.completed, err, c.want)
		}
	}

	linked := wo("open", false)
	if _, err := s.Pool().Exec(ctx, `
		INSERT INTO mes_alerts (severity, message, attrs)
		VALUES ('warn', 'fault', jsonb_build_object('kind', $1::text, 'work_order', $2::text))`,
		FaultReportKind, linked); err != nil {
		t.Fatalf("fault report: %v", err)
	}
	if err := s.DeleteWorkOrder(ctx, linked); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "fault report") {
		t.Errorf("fault-linked work order: err = %v, want a conflict", err)
	}
}
