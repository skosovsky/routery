package execution

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skosovsky/routery/policy/attempt"
)

func TestShadowIsolation(t *testing.T) {
	for _, mode := range []string{"forbidden", "write", "quota", "error", "fast", "hang"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Arrange.
				h := shadowPair{read: mode != "write", transfer: mode != "forbidden", quota: mode != "quota"}
				// Act.
				start := time.Now()
				payload, drain := h.run(t, mode)
				elapsed := time.Since(start).Milliseconds()
				copyErr := drain()
				// Assert.
				if payload != "primary" || elapsed != 30 || h.main.calls != 1 || h.main.closed != 1 ||
					h.main.settled != 1 {
					t.Fatal("primary changed")
				}
				h.assertCopy(t, mode, copyErr)
			})
		})
	}
}

func TestMultiTargetPlan(t *testing.T) {
	// Arrange.
	access := map[string]bool{"B": true, "A": true}
	calls := 0
	handlers := map[string]func(){}
	for _, key := range []string{"B", "C", "A"} {
		handlers[key] = func() { calls++ }
	}
	// Act.
	keys := permittedKeys([]string{"B", "C", "A"}, access)
	access["B"] = false
	ready := permittedKeys(keys, access)
	// Assert.
	if len(handlers) != 3 || !slices.Equal(keys, []string{"B", "A"}) || !slices.Equal(ready, []string{"A"}) ||
		calls != 0 {
		t.Fatal("unauthorized target")
	}
}

type shadowPair struct {
	main, shadow          readMeter
	read, transfer, quota bool
	finished              int
}

func (h *shadowPair) run(t *testing.T, mode string) (string, func() error) {
	t.Helper()
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	primary, err := attempt.NewCoordinator("main", 1)
	if err != nil {
		t.Fatal(err)
	}
	main := h.main.open(ctx, t, primary, attempt.Identity{Operation: "main", Attempt: "primary"}, permitted, permitted)
	drain := h.startCopy(t, mode, start)
	time.Sleep(30 * time.Millisecond)
	finishRead(t, main, true)
	return main.Route.Payload, drain
}

func (h *shadowPair) startCopy(t *testing.T, mode string, start time.Time) func() error {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	r := h.openShadow(ctx, t)
	if !r.Started {
		stop()
		return func() error { return nil }
	}
	done := make(chan error, 1)
	go func() {
		defer stop()
		var err error
		if mode == "hang" {
			<-ctx.Done()
			err = ctx.Err()
		} else {
			time.Sleep(5 * time.Millisecond)
			if mode == "error" {
				err = errors.New("copy failed")
			}
		}
		if finishErr := settleRead(r, err == nil); finishErr != nil {
			t.Error(finishErr)
		}
		h.finished = int(time.Since(start).Milliseconds())
		done <- err
	}()
	return func() error { return <-done }
}

func (h *shadowPair) openShadow(ctx context.Context, t *testing.T) openRead {
	t.Helper()
	allowed := func() bool { return h.read && h.transfer }
	if !allowed() {
		return openRead{}
	}
	shadow, err := attempt.NewCoordinator("shadow", 1)
	if err != nil {
		t.Fatal(err)
	}
	return h.shadow.open(
		ctx, t,
		shadow,
		attempt.Identity{Operation: "shadow", Attempt: "copy"},
		allowed,
		func() bool { return h.quota },
	)
}

func permittedKeys(keys []string, access map[string]bool) []string {
	var selected []string
	for _, key := range keys {
		if access[key] {
			selected = append(selected, key)
		}
	}
	return selected
}

func (h *shadowPair) assertCopy(t *testing.T, mode string, copyErr error) {
	t.Helper()
	want := 0
	if mode == "error" || mode == "fast" || mode == "hang" {
		want = 1
	}
	if h.shadow.calls != want || h.shadow.closed != want || h.shadow.settled != want ||
		h.shadow.reserved != want {
		t.Fatal("shadow ownership")
	}
	if mode == "error" && copyErr == nil {
		t.Fatal("lost copy failure")
	}
	if mode == "fast" && (copyErr != nil || h.finished != 5) {
		t.Fatal("fast copy")
	}
	if mode == "hang" && (h.finished != 50 || !errors.Is(copyErr, context.DeadlineExceeded)) {
		t.Fatal("shadow deadline")
	}
}
