package execution

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/skosovsky/routery"
	"github.com/skosovsky/routery/policy/attempt"
	"github.com/skosovsky/routery/policy/quota"
)

func TestDelayedReadGates(t *testing.T) {
	for _, change := range []string{"fast", "tie", "cancel", "access", "binding", "permission", "published", "deadline", "quota", "during admit", "slow"} {
		t.Run(change, func(t *testing.T) {
			// Arrange.
			sample := readSample{first: 40, end: 90, change: change}
			switch change {
			case "fast":
				sample.first, sample.end = 2, 8
			case "tie":
				sample.first, sample.end = 5, 20
			case "published":
				sample.first, sample.publish = 5, true
			}
			// Act.
			got := simulateRead(t, sample, 20, false)
			// Assert.
			assertReadGates(t, change, got)
		})
	}
}

func TestDelayedReadExperiment(t *testing.T) {
	// Arrange.
	training := trainingReads()
	if learnedDelay(training[:99], true) != 0 || learnedDelay(nil, false) != 0 {
		t.Fatal("premature quantile")
	}
	first, complete := learnedDelay(training, true), learnedDelay(training, false)
	if first != 12 || complete != 15 {
		t.Fatal("wrong p90")
	}
	control := heldOutReads()
	// Act.
	baseline := measureReads(t, control, 0, false)
	// Assert.
	t.Logf("single %+v", baseline)
	if baseline.first95 != 60 || baseline.first99 != 120 || baseline.p95 != 100 || baseline.p99 != 120 ||
		baseline.errors != 1 ||
		baseline.timeouts != 1 ||
		baseline.copies != 0 {
		t.Fatal("bad baseline")
	}
	for _, plan := range []struct {
		delay int
		first bool
	}{{20, true}, {20, false}, {first, true}, {complete, false}} {
		got := measureReads(t, control, plan.delay, plan.first)
		t.Logf("delay=%d first=%t %+v", plan.delay, plan.first, got)
		wantCopies := 8
		if plan.first {
			wantCopies = 5
		}
		promote := got.p95 < baseline.p95 && got.p99 < baseline.p99 && got.copies <= 10 &&
			got.errors+got.timeouts <= baseline.errors+baseline.timeouts
		if got.first95 != plan.delay+5 || got.first99 != 120 {
			t.Fatal("fragment distribution")
		}
		if promote || got.copies != wantCopies || got.p95 >= baseline.p95 || got.p99 != baseline.p99 ||
			got.errors != 1 ||
			got.timeouts != 1 ||
			got.late != got.copies+1 {
			t.Fatal("unexpected experiment result")
		}
	}
}

type readSample struct {
	first, end                  int
	publish, failed, slowBackup bool
	change                      string
}
type readMeter struct {
	admissions, reserved, calls, closed, settled, released int
}
type openRead = Result[routery.BasicKind, routery.BasicReason, string]

func (m *readMeter) open(
	ctx context.Context,
	t *testing.T,
	coord *attempt.Coordinator,
	id attempt.Identity,
	allowed func() bool,
	admit func() bool,
) openRead {
	t.Helper()
	boundary := testBoundary{
		Fresh: func(context.Context, string) error {
			if !allowed() {
				return errors.New("stale")
			}
			return nil
		},
		Admit: func(context.Context, string, attempt.Identity) (Admission, error) {
			m.admissions++
			if !admit() {
				return Admission{Status: quota.Denied}, nil
			}
			m.reserved++
			return Admission{Status: quota.Admitted, Finish: func(_ context.Context, event attempt.Event) error {
				m.settled++
				if event.Outcome == attempt.NotExecuted {
					m.released++
				}
				return nil
			}}, nil
		},
		CleanupContext: cleanupContext,
		Dispatch: func(call routery.RouteCall[string], receipt *Receipt) (routery.BasicRouteResult[string], error) {
			m.calls++
			result := routery.BasicHandled(call.Request)
			result.Lifetime = routery.NewLifetime(func() error { m.closed++; return nil })
			return result, receipt.Record(attempt.Event{Identity: id, Phase: attempt.StreamOpened})
		},
	}
	result, err := boundary.Run(routery.NewRouteCall(ctx, id.Attempt), coord, id)
	if err != nil && allowed() && ctx.Err() == nil {
		t.Fatal(err)
	}
	return result
}

func finishRead(t *testing.T, r openRead, success bool) {
	t.Helper()
	if err := settleRead(r, success); err != nil {
		t.Fatal(err)
	}
}

func settleRead(r openRead, success bool) error {
	if !r.Started {
		return nil
	}
	event, _, err := r.Receipt.Snapshot()
	if err != nil {
		return errors.Join(err, r.Route.Lifetime.Close())
	}
	event.Phase = attempt.Terminal
	if success {
		event.Outcome = attempt.Completed
	}
	err = errors.Join(r.Receipt.Record(event), r.Route.Lifetime.Close())
	_, _, settlementErr := r.Receipt.Snapshot()
	return errors.Join(err, settlementErr)
}

type readRun struct {
	primary, copy                   readMeter
	remaining, elapsed, late, first int
	failed, timeout                 bool
}

func permitted() bool { return true }

func simulateRead(t *testing.T, s readSample, delay int, firstOnly bool) readRun {
	t.Helper()
	coord, id := setup(t)
	var run readRun
	main := run.primary.open(t.Context(), t, coord, id, permitted, permitted)
	_, remaining, err := main.Receipt.Snapshot()
	if err != nil || remaining != 1 || !main.Started {
		t.Fatal("early attempt")
	}
	var second openRead
	// Virtual time advances to the earliest event. Completion wins a timer tie.
	if delay > 0 && delay < s.end && delay < 120 && (!firstOnly || s.first > delay) {
		second = startDuplicate(t, s, delay, coord, main, &run.copy)
	}
	_, run.remaining, err = main.Receipt.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	run.complete(t, s, delay, main, second)
	return run
}

func startDuplicate(
	t *testing.T,
	s readSample,
	now int,
	coord *attempt.Coordinator,
	main openRead,
	meter *readMeter,
) openRead {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if s.change == "cancel" {
		cancel()
	}
	if s.publish && s.first <= now {
		event, _, err := main.Receipt.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		event.Committed = true
		if err = main.Receipt.Record(event); err != nil {
			t.Fatal(err)
		}
	}
	deadline := 120
	if s.change == "deadline" {
		deadline = now
	}
	access := s.change != "access"
	allowed := func() bool {
		event, _, err := main.Receipt.Snapshot()
		return err == nil && !event.Committed && ctx.Err() == nil && access && s.change != "permission" &&
			s.change != "binding" &&
			now < deadline
	}
	if !allowed() {
		return openRead{}
	}
	admit := func() bool {
		if s.change == "during admit" {
			access = false
		}
		return s.change != "quota"
	}
	return meter.open(ctx, t, coord, attempt.Identity{Operation: "operation", Attempt: "duplicate"}, allowed, admit)
}

func (r *readRun) complete(t *testing.T, s readSample, delay int, main, second openRead) {
	t.Helper()
	// Model physical returns separately from client completion. The slow
	// transport may ignore cancellation. Drain both lifetimes on return.
	copyEnd := delay + 10
	if s.slowBackup {
		copyEnd = delay + 150
	}
	r.resolve(t, s, delay, copyEnd, main, second.Started)
	if second.Started && copyEnd < s.end {
		finishRead(t, second, true)
		finishRead(t, main, !s.failed)
	} else {
		finishRead(t, main, !s.failed)
		finishRead(t, second, true)
	}
	if s.end > r.elapsed {
		r.late++
	}
	if second.Started && copyEnd > r.elapsed {
		r.late++
	}
	for _, m := range []readMeter{r.primary, r.copy} {
		if m.calls != m.closed || m.settled != m.reserved {
			t.Fatal("unsettled read")
		}
	}
}

func trainingReads() []readSample {
	rows := make([]readSample, 100)
	for i := range rows {
		rows[i] = readSample{first: 12, end: 15}
		if i >= 90 {
			rows[i] = readSample{first: 40, end: 70}
		}
	}
	return rows
}
func learnedDelay(rows []readSample, first bool) int {
	if len(rows) < 100 {
		return 0
	}
	values := make([]int, len(rows))
	for i, row := range rows {
		values[i] = row.end
		if first {
			values[i] = row.first
		}
	}
	return nearestRank(values, 90)
}
func nearestRank(values []int, p int) int {
	slices.Sort(values)
	return values[(len(values)*p+99)/100-1]
}
func heldOutReads() []readSample {
	rows := make([]readSample, 100)
	for i := range rows {
		switch {
		case i < 90:
			rows[i] = readSample{first: 4, end: 10}
		case i < 93:
			rows[i] = readSample{first: 5, end: 80}
		case i < 97:
			rows[i] = readSample{first: 60, end: 100}
		case i == 97:
			rows[i] = readSample{first: 4, end: 70, publish: true}
		case i == 98:
			rows[i] = readSample{first: 5, end: 8, failed: true}
		default:
			rows[i] = readSample{first: 130, end: 150, slowBackup: true}
		}
	}
	return rows
}

type readMetrics struct{ first95, first99, p95, p99, copies, errors, timeouts, late int }

func measureReads(t *testing.T, rows []readSample, delay int, first bool) readMetrics {
	t.Helper()
	var result readMetrics
	fragments := make([]int, len(rows))
	elapsed := make([]int, len(rows))
	for i, row := range rows {
		run := simulateRead(t, row, delay, first)
		fragments[i] = run.first
		elapsed[i] = run.elapsed
		if run.timeout || run.failed {
			fragments[i], elapsed[i] = 120, 120
		}
		result.copies += run.copy.calls
		result.late += run.late
		if run.failed {
			result.errors++
		}
		if run.timeout {
			result.timeouts++
		}
	}
	result.first95, result.first99 = nearestRank(fragments, 95), nearestRank(fragments, 99)
	result.p95, result.p99 = nearestRank(elapsed, 95), nearestRank(elapsed, 99)
	return result
}

func assertReadGates(t *testing.T, change string, got readRun) {
	t.Helper()
	want := 0
	if change == "slow" {
		want = 1
	}
	if got.copy.calls != want || got.copy.settled != got.copy.reserved {
		t.Fatal(change, got)
	}
	if change == "during admit" {
		if got.copy.released != 1 || got.copy.reserved != 1 {
			t.Fatal("stale reservation")
		}
	} else if got.copy.reserved != want {
		t.Fatal("unexpected reservation")
	}
	if change == "quota" && got.copy.admissions != 1 {
		t.Fatal("missing denial")
	}
	if change == "tie" || change == "fast" {
		if got.copy.admissions != 0 || got.remaining != 1 {
			t.Fatal("early registration")
		}
	}
}

func TestReadAfterStart(t *testing.T) {
	// Arrange.
	visible := readSample{first: 21, end: 90, publish: true}
	late := readSample{first: 130, end: 150, failed: true, slowBackup: true}
	// Act.
	pinned := simulateRead(t, visible, 20, false)
	expired := simulateRead(t, late, 20, false)
	// Assert.
	if pinned.elapsed != 90 || pinned.copy.calls != 1 {
		t.Error("changed a published result")
	}
	if !expired.timeout || expired.failed || expired.late != 2 {
		t.Error("late error counted twice")
	}
}

func (r *readRun) resolve(t *testing.T, s readSample, delay, copyEnd int, main openRead, started bool) {
	t.Helper()
	r.first, r.elapsed = s.first, s.end
	published := s.publish && s.first < 120 && (!started || s.first <= copyEnd)
	if published {
		event, _, err := main.Receipt.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if !event.Committed {
			event.Committed = true
			if err = main.Receipt.Record(event); err != nil {
				t.Fatal(err)
			}
		}
	}
	if started && !published && (copyEnd < s.end || s.failed) {
		r.first, r.elapsed = delay+5, copyEnd
		r.timeout = copyEnd >= 120
		r.elapsed = min(r.elapsed, 120)
		return
	}
	r.timeout = s.end >= 120
	r.failed = s.failed && !r.timeout
	r.elapsed = min(r.elapsed, 120)
}

func TestReadFailureWithPendingCopy(t *testing.T) {
	// Arrange.
	s := readSample{first: 21, end: 25, publish: true, failed: true}
	// Act.
	pinned := simulateRead(t, s, 20, false)
	s.publish = false
	rescued := simulateRead(t, s, 20, false)
	s.slowBackup = true
	expired := simulateRead(t, s, 20, false)
	// Assert.
	if pinned.elapsed != 25 || !pinned.failed || pinned.timeout || pinned.late != 1 {
		t.Error("return after published failure")
	}
	if rescued.failed || rescued.timeout || rescued.elapsed != 30 || rescued.late != 0 {
		t.Error("missed rescue")
	}
	if expired.failed || !expired.timeout || expired.late != 1 {
		t.Error("pending copy deadline")
	}
}
