package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAppActivityKeepsChangesDownloadsAndErrors(t *testing.T) {
	s, ctx := assetDeletePool(t)
	stamp := uuid.NewString()[:8]
	amina := AppActor{ID: "amina-" + stamp, Name: "Amina " + stamp, Email: "amina" + stamp + "@example.test"}
	brian := AppActor{ID: "brian-" + stamp, Name: "Brian " + stamp}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(ctx, `DELETE FROM mes_app_activity WHERE actor_id = ANY($1)`, []string{amina.ID, brian.ID})
	})
	put := func(who AppActor, in AppActivityInput, want bool) {
		t.Helper()
		if ok, err := s.RecordAppActivity(ctx, who, in); err != nil || ok != want {
			t.Fatalf("record %+v = %v, %v; want %v", in, ok, err, want)
		}
	}

	put(amina, AppActivityInput{Action: "Downloaded", Module: "production", Entity: "maintenance-reports", RecordLabel: "100%_costs",
		Details: strings.Repeat("é", 1500), Meta: map[string]any{"report": "costs", "rows": 3}}, true)
	put(brian, AppActivityInput{Action: "Created", Module: "production", Entity: "work-orders", RecordLabel: "WO-1"}, true)
	put(brian, AppActivityInput{Action: "Actioned", Module: "production", Entity: "work-orders", Meta: map[string]any{"big": strings.Repeat("x", 5000)}}, true)
	if _, err := s.RecordAppActivity(ctx, amina, AppActivityInput{Action: "PageView"}); !errors.Is(err, ErrBadInput) {
		t.Fatalf("page view = %v; want refused", err)
	}
	if _, err := s.RecordAppActivity(ctx, AppActor{}, AppActivityInput{Action: "Created"}); err == nil {
		t.Fatal("an event with nobody behind it was kept")
	}

	// The same error again within minutes is one row; another reason or another
	// person's is its own.
	fail := AppActivityInput{Action: "Tried", Module: "errors", Entity: "production", Details: "HTTP 502"}
	put(amina, fail, true)
	put(amina, fail, false)
	put(brian, fail, true)
	fail.Details = "HTTP 409"
	put(amina, fail, true)

	mine, err := s.ListAppActivity(ctx, AppActivityFilter{ActorID: amina.ID})
	if err != nil || len(mine) != 3 {
		t.Fatalf("amina's rows = %d, %v; want 3", len(mine), err)
	}
	got, _ := s.ListAppActivity(ctx, AppActivityFilter{ActorID: amina.ID, Query: "100%_c"})
	if len(got) != 1 || got[0].Meta["report"] != "costs" || len([]rune(got[0].Details)) != 1000 {
		t.Fatalf("download row = %+v", got)
	}
	if got, _ := s.ListAppActivity(ctx, AppActivityFilter{User: brian.Name, Action: "Actioned"}); len(got) != 1 || len(got[0].Meta) != 0 {
		t.Fatalf("oversized extras = %+v; want the event without them", got)
	}
	if got, _ := s.ListAppActivity(ctx, AppActivityFilter{User: stamp, Module: "ERRORS", Limit: 2}); len(got) != 2 {
		t.Fatalf("limit = %d rows; want 2", len(got))
	}
}
