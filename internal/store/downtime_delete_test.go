package store

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"iag-mes/backend/internal/events"
	"iag-mes/backend/internal/outbox"
)

// Deleting an open stop used to remove the row and nothing else: the machine
// stayed "down" here and in production, with no stop left to end.
func TestDeleteOpenDowntimeFreesTheMachine(t *testing.T) {
	s, ctx := assetDeletePool(t)
	bus := events.New(events.Config{Enabled: true, Brokers: []string{"127.0.0.1:1"}})
	bus.SetOutbox(outbox.NewStore(s.Pool()))
	t.Cleanup(func() { _ = bus.Close() })
	s.SetEventBus(bus)

	status := func(tag string) (st string) {
		t.Helper()
		if err := s.Pool().QueryRow(ctx, `SELECT status FROM mes_assets WHERE tag=$1`, tag).Scan(&st); err != nil {
			t.Fatalf("status: %v", err)
		}
		return st
	}
	ended := func(tag string) (out []map[string]any) {
		t.Helper()
		rows, err := s.Pool().Query(ctx, `SELECT payload FROM mes_event_outbox WHERE event_type=$1 AND payload::text LIKE '%'||$2||'%'`,
			events.TypeDowntimeEnded, tag)
		if err != nil {
			t.Fatalf("outbox: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				t.Fatalf("scan: %v", err)
			}
			var env struct {
				Data map[string]any `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				t.Fatalf("payload: %v", err)
			}
			out = append(out, env.Data)
		}
		return out
	}
	stop := func(d DowntimeEvent) *DowntimeEvent {
		t.Helper()
		d.Category = "unplanned"
		ev, err := s.CreateDowntimeEvent(ctx, d)
		if err != nil {
			t.Fatalf("stop: %v", err)
		}
		return ev
	}
	remove := func(id uuid.UUID) {
		t.Helper()
		if err := s.DeleteDowntimeEvent(ctx, id.String()); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
	began := time.Now().Add(-90 * time.Minute).UTC().Truncate(time.Second)

	t.Run("the only open stop", func(t *testing.T) {
		tag := newMachine(t, s, ctx)
		remove(stop(DowntimeEvent{AssetTag: tag, StartedAt: began}).ID)
		if st := status(tag); st != "idle" {
			t.Fatalf("machine is %q, want idle", st)
		}
		got := ended(tag)
		if len(got) != 1 || got[0]["timestamp"] != began.Format(time.RFC3339) {
			t.Fatalf("want one end stamped with the stop's start %s, got %v", began.Format(time.RFC3339), got)
		}
	})

	t.Run("another stop is still open", func(t *testing.T) {
		tag := newMachine(t, s, ctx)
		wrong := stop(DowntimeEvent{AssetTag: tag, StartedAt: began})
		right := stop(DowntimeEvent{AssetTag: tag, StartedAt: began})
		remove(wrong.ID)
		if st := status(tag); st != "down" {
			t.Fatalf("machine is %q, want down", st)
		}
		if got := ended(tag); len(got) != 0 {
			t.Fatalf("production was told the stop ended: %v", got)
		}
		remove(right.ID)
		if st := status(tag); st != "idle" {
			t.Fatalf("machine is %q, want idle", st)
		}
	})

	t.Run("a finished or planned stop changes nothing", func(t *testing.T) {
		tag := newMachine(t, s, ctx)
		over, from := began.Add(time.Hour), time.Now().Add(time.Hour)
		done := stop(DowntimeEvent{AssetTag: tag, StartedAt: began, EndedAt: &over})
		planned := stop(DowntimeEvent{AssetTag: tag, State: "scheduled", PlannedStart: &from})
		before := status(tag)
		remove(done.ID)
		remove(planned.ID)
		if st := status(tag); st != before {
			t.Fatalf("machine went from %q to %q", before, st)
		}
		if got := ended(tag); len(got) != 0 {
			t.Fatalf("production was told a stop ended: %v", got)
		}
	})

	t.Run("a retired machine stays retired", func(t *testing.T) {
		tag := newMachine(t, s, ctx)
		ev := stop(DowntimeEvent{AssetTag: tag, StartedAt: began})
		if _, err := s.Pool().Exec(ctx, `UPDATE mes_assets SET status='retired' WHERE tag=$1`, tag); err != nil {
			t.Fatalf("retire: %v", err)
		}
		remove(ev.ID)
		if st := status(tag); st != "retired" {
			t.Fatalf("machine is %q, want retired", st)
		}
	})

	if err := s.DeleteDowntimeEvent(ctx, uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown stop: want not found, got %v", err)
	}
}
