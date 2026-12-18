package store

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"iag-mes/backend/migrations"
)

func woSeq(t *testing.T, num string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(strings.TrimPrefix(num, "WO-"), 10, 64)
	if err != nil || !strings.HasPrefix(num, "WO-") {
		t.Fatalf("%q is not WO-<n>", num)
	}
	return n
}

// Work orders raised at the same moment each get their own number. With
// MAX+1 they read the same MAX and all but one failed on UNIQUE(num).
func TestWorkOrderNumbersDistinctUnderConcurrency(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)

	const n = 25
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		nums = map[string]bool{}
		errs []error
	)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			num, err := st.NextWorkOrderNum(ctx)
			if err == nil {
				_, err = st.CreateWorkOrder(ctx, WorkOrder{Num: num, Title: fmt.Sprintf("race %d", i), AssetTag: tag})
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			nums[num] = true
		}()
	}
	close(start)
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("%d of %d creates failed, first: %v", len(errs), n, errs[0])
	}
	if len(nums) != n {
		t.Fatalf("got %d distinct numbers for %d work orders", len(nums), n)
	}
	for num := range nums {
		if woSeq(t, num) <= 2280 {
			t.Fatalf("%s is below the WO-2281 floor", num)
		}
	}
}

// Numbering carries on after the highest WO number in use, and a number a
// caller chose by hand is skipped rather than handed out twice.
func TestWorkOrderNumbersContinueAfterExistingMax(t *testing.T) {
	st, ctx := phase2Store(t)
	_, tag := machine(t, st, ctx)

	first, err := st.NextWorkOrderNum(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cur := woSeq(t, first)

	// Someone typed the next number by hand: it must be skipped.
	typed := fmt.Sprintf("WO-%d", cur+1)
	if _, err := st.CreateWorkOrder(ctx, WorkOrder{Num: typed, Title: "typed", AssetTag: tag}); err != nil {
		t.Fatalf("create %s: %v", typed, err)
	}
	next, err := st.NextWorkOrderNum(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Other DB tests may raise work orders meanwhile, so only "past it".
	if next == typed || woSeq(t, next) <= cur+1 {
		t.Fatalf("after hand-typed %s got %s", typed, next)
	}

	// A taken number is a 409, not a 500.
	if _, err := st.CreateWorkOrder(ctx, WorkOrder{Num: typed, Title: "again", AssetTag: tag}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate %s: want ErrConflict, got %v", typed, err)
	}

	// Rows already well past the counter (as in prod before 020 ran): the
	// migration moves the counter up to them, so the next is MAX+1.
	high := fmt.Sprintf("WO-%d", cur+500)
	if _, err := st.CreateWorkOrder(ctx, WorkOrder{Num: high, Title: "high", AssetTag: tag}); err != nil {
		t.Fatalf("create %s: %v", high, err)
	}
	sql, err := migrations.FS.ReadFile("020_work_order_num_seq.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("re-run 020: %v", err)
	}
	// Other tests in this database type their own WO numbers, so the
	// highest in use may be above ours: read it.
	var maxInUse int64
	if err := st.pool.QueryRow(ctx, `
		SELECT MAX(substring(num FROM 4)::bigint) FROM mes_work_orders
		WHERE num ~ '^WO-[0-9]{1,18}$'`).Scan(&maxInUse); err != nil {
		t.Fatal(err)
	}
	after, err := st.NextWorkOrderNum(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := woSeq(t, after); got != maxInUse+1 {
		t.Fatalf("after re-run got %s, want WO-%d (highest in use + 1)", after, maxInUse+1)
	}

	// Re-running never moves the counter back down.
	if _, err := st.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("re-run 020: %v", err)
	}
	again, err := st.NextWorkOrderNum(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if woSeq(t, again) <= woSeq(t, after) {
		t.Fatalf("second re-run moved the counter back: %s after %s", again, after)
	}
}
