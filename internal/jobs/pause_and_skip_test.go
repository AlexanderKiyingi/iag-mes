package jobs

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/store"
)

type pmRig struct {
	t    *testing.T
	ctx  context.Context
	st   *store.Store
	pool *pgxpool.Pool
	tag  string
}

func newPMRig(t *testing.T) pmRig {
	t.Helper()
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
	st := store.New(pool)
	sfx := uuid.NewString()[:6]
	if _, err := st.CreatePlant(ctx, store.Plant{Code: "ps-" + sfx, Name: sfx}); err != nil {
		t.Fatal(err)
	}
	sec, err := st.CreateSection(ctx, "ps-"+sfx, store.Section{Code: "a", Name: "A", LineType: "general"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAsset(ctx, sec.ID, store.Asset{Tag: "PS-" + sfx, Name: "M", Category: "roaster"}); err != nil {
		t.Fatal(err)
	}
	return pmRig{t, ctx, st, pool, "PS-" + sfx}
}

func (r pmRig) schedule(attrs map[string]any, due time.Time) *store.PMSchedule {
	r.t.Helper()
	tpl, err := r.st.CreatePMTemplate(r.ctx, store.PMTemplate{Code: "T-" + uuid.NewString()[:6], Name: "Service", IntervalDays: 30, Attrs: attrs})
	if err != nil {
		r.t.Fatal(err)
	}
	sch, err := r.st.CreatePMSchedule(r.ctx, store.PMSchedule{TemplateID: tpl.ID, AssetTag: r.tag, NextDueAt: due})
	if err != nil {
		r.t.Fatal(err)
	}
	return sch
}

// run is the hourly job; it answers how many jobs the schedule has had, and the newest.
func (r pmRig) run(id uuid.UUID) (n int, num string) {
	r.t.Helper()
	SyncPreventiveMaintenance(r.ctx, r.st)
	if err := r.pool.QueryRow(r.ctx, `
		SELECT COUNT(*), COALESCE((ARRAY_AGG(num ORDER BY created_at DESC))[1], '')
		FROM mes_work_orders WHERE pm_schedule_id = $1`, id).Scan(&n, &num); err != nil {
		r.t.Fatal(err)
	}
	return n, num
}

func (r pmRig) next(id uuid.UUID) store.PMSchedule {
	r.t.Helper()
	list, err := r.st.ListPMSchedules(r.ctx, r.tag)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, s := range list {
		if s.ID == id {
			return s
		}
	}
	r.t.Fatal("schedule gone")
	return store.PMSchedule{}
}

func (r pmRig) status(num, status string) {
	r.t.Helper()
	if _, err := r.st.PatchWorkOrder(r.ctx, num, store.WorkOrderPatch{Status: &status}); err != nil {
		r.t.Fatal(err)
	}
}

func TestCancellingAServiceSkipsItOnce(t *testing.T) {
	r := newPMRig(t)
	due := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	sch := r.schedule(map[string]any{"fixed_dates": true}, due)
	_, num := r.run(sch.ID)
	r.status(num, "cancelled")
	want := due.AddDate(0, 0, 30)
	if n, _ := r.run(sch.ID); n != 1 {
		t.Fatalf("%d jobs raised for one service", n)
	}
	if got := r.next(sch.ID); !got.NextDueAt.Equal(want) || got.LastDoneAt != nil {
		t.Fatalf("after cancelling: %+v, want next %v", got, want)
	}
	// Reopened and done after all, twice: the date moves no further.
	r.status(num, "open")
	for range 2 {
		if _, err := r.st.CompleteWorkOrder(r.ctx, num); err != nil {
			t.Fatal(err)
		}
		r.status(num, "open")
	}
	if got := r.next(sch.ID); !got.NextDueAt.Equal(want) || got.LastDoneAt == nil {
		t.Fatalf("after doing it: %+v, want next %v", got, want)
	}
}

func TestDeletingAServiceJobSkipsItOnce(t *testing.T) {
	r := newPMRig(t)
	due := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	sch := r.schedule(nil, due)
	_, num := r.run(sch.ID)
	if err := r.st.DeleteWorkOrder(r.ctx, num); err != nil {
		t.Fatal(err)
	}
	if n, _ := r.run(sch.ID); n != 0 || !r.next(sch.ID).NextDueAt.Equal(due.AddDate(0, 0, 30)) {
		t.Fatalf("%d jobs, next %v", n, r.next(sch.ID).NextDueAt)
	}
}

func TestSkippingAnHoursServiceCountsFromTheSkip(t *testing.T) {
	r := newPMRig(t)
	due := time.Now().UTC().AddDate(0, 0, 200).Truncate(time.Second)
	sch := r.schedule(map[string]any{"interval_hours": 500.0}, due)
	start := time.Now().Add(-72 * time.Hour)
	for _, m := range []store.MeterReadingInput{{Value: 100, RecordedAt: &start}, {Value: 700}} {
		if _, err := r.st.RecordMeterReading(r.ctx, r.tag, m); err != nil {
			t.Fatal(err)
		}
	}
	_, num := r.run(sch.ID)
	if num == "" {
		t.Fatal("no job for 600 of 500 hours")
	}
	r.status(num, "cancelled")
	if n, _ := r.run(sch.ID); n != 1 {
		t.Fatalf("%d jobs raised for one service", n)
	}
	// The calendar date was not near, so it stays.
	if got := r.next(sch.ID); got.SkippedAt == nil || !got.NextDueAt.Equal(due) {
		t.Fatalf("after cancelling: %+v", got)
	}
}

func TestPausedScheduleRaisesNothing(t *testing.T) {
	r := newPMRig(t)
	sch := r.schedule(nil, time.Now().UTC().Add(-48*time.Hour))
	set := func(paused bool) {
		t.Helper()
		if _, err := r.st.PatchPMSchedule(r.ctx, sch.ID, store.PMSchedulePatch{Paused: &paused}); err != nil {
			t.Fatal(err)
		}
	}
	set(true)
	if n, _ := r.run(sch.ID); n != 0 {
		t.Fatalf("paused schedule raised %d", n)
	}
	if got := r.next(sch.ID); got.PausedAt == nil || got.Status != "scheduled" {
		t.Fatalf("paused: %+v", got)
	}
	set(false)
	if n, _ := r.run(sch.ID); n != 1 {
		t.Fatalf("resumed schedule raised %d", n)
	}
}

func (r pmRig) alerts() (n int) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `SELECT COUNT(*) FROM mes_alerts WHERE source = $1`, r.tag).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// A service whose job was raised in good time is still reported once it is
// late, and only once.
func TestLateServiceIsReportedOnce(t *testing.T) {
	r := newPMRig(t)
	now := time.Now().UTC()
	sch := r.schedule(nil, now.Add(2*time.Hour))
	if n, _ := r.run(sch.ID); n != 1 || r.alerts() != 0 {
		t.Fatalf("raised in time: %d jobs, %d alerts", n, r.alerts())
	}
	move := func(due time.Time) {
		t.Helper()
		if _, err := r.pool.Exec(r.ctx, `UPDATE mes_pm_schedules SET next_due_at = $2 WHERE id = $1`, sch.ID, due); err != nil {
			t.Fatal(err)
		}
	}
	move(now.Truncate(24 * time.Hour)) // earlier today
	r.run(sch.ID)
	if got := r.next(sch.ID).Status; got != "scheduled" || r.alerts() != 0 {
		t.Fatalf("due today: %s, %d alerts", got, r.alerts())
	}
	move(now.Add(-48 * time.Hour))
	for range 2 {
		if n, _ := r.run(sch.ID); n != 1 {
			t.Fatalf("%d jobs", n)
		}
	}
	if got := r.next(sch.ID).Status; got != "overdue" || r.alerts() != 1 {
		t.Fatalf("two days late: %s, %d alerts", got, r.alerts())
	}
}

func TestHoursServiceIsDueWhenTheHoursRunOut(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name     string
		last     float64 // 100 h ten days ago, this now; interval 500 h
		from, to time.Duration
	}{
		{"run out", 700, -time.Hour, time.Hour},
		{"nearly out", 560, 20 * time.Hour, 22 * time.Hour}, // 40 h left at 46 h a day
	} {
		r := newPMRig(t)
		sch := r.schedule(map[string]any{"interval_hours": 500.0}, now.AddDate(0, 0, 200))
		start := now.AddDate(0, 0, -10)
		for _, m := range []store.MeterReadingInput{{Value: 100, RecordedAt: &start}, {Value: c.last}} {
			if _, err := r.st.RecordMeterReading(r.ctx, r.tag, m); err != nil {
				t.Fatal(err)
			}
		}
		_, num := r.run(sch.ID)
		wo, err := r.st.GetWorkOrder(r.ctx, num)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if in := wo.DueAt.Sub(now); in < c.from || in > c.to {
			t.Fatalf("%s: due in %v", c.name, in)
		}
	}
}

func TestJobsRunForEveryFactoryWhenNoneIsNamed(t *testing.T) {
	seen := map[string]bool{}
	a, b := newPMRig(t), newPMRig(t)
	n, err := forPlants(a.ctx, a.st, "", func(_ context.Context, _ *store.Store, plant string) (int, error) {
		seen[plant] = true
		return 1, nil
	})
	if err != nil || n != len(seen) || !seen["ps-"+a.tag[3:]] || !seen["ps-"+b.tag[3:]] {
		t.Fatalf("%d, %v, %v", n, seen, err)
	}
}
