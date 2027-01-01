package store

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDowntimeBetweenFindsOldStops(t *testing.T) {
	s, ctx := assetDeletePool(t)
	tag := "DB-" + uuid.NewString()[:8]
	at := func(day int) time.Time { return time.Date(2026, 3, day, 9, 0, 0, 0, time.UTC) }
	add := func(state string, from time.Time, to *time.Time) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `INSERT INTO mes_downtime_events (asset_tag, category, reason, state, started_at, ended_at)
			VALUES ($1, 'unplanned', $2, $2, $3, $4)`, tag, state, from, to); err != nil {
			t.Fatal(err)
		}
	}
	end := at(3)
	add("closed", at(2), &end)
	add("cancelled", at(2), nil)
	add("scheduled", at(2), nil)
	add("open", at(20), nil) // still down
	count := func(from, to time.Time) (n int) {
		t.Helper()
		got, err := s.ListDowntimeBetween(ctx, from, to)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range got {
			if d.AssetTag == tag {
				n++
			}
		}
		return
	}
	for _, c := range []struct {
		from, to time.Time
		want     int
	}{{at(1), at(31), 2}, {at(2).Add(time.Hour), at(5), 1}, {at(4), at(5), 0}, {at(21), at(22), 1}} {
		if n := count(c.from, c.to); n != c.want {
			t.Errorf("%s to %s: %d stops, want %d", c.from, c.to, n, c.want)
		}
	}
}
