package routery_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/skosovsky/routery"
)

func ExampleRouteTable() {
	type Request struct{ Destination string }
	type Kind string
	type Reason string
	table := routery.NewRouteTable[Request, Kind, Reason, string]()
	table.Route(
		"local",
		0,
		func(req Request) bool { return req.Destination == "local" },
		func(routery.RouteCall[Request]) (routery.RouteResult[Kind, Reason, string], error) {
			return routery.Handled(Kind("answer"), Reason("local"), "hello"), nil
		},
	)
	table.Fallback(func(routery.RouteCall[Request]) (routery.RouteResult[Kind, Reason, string], error) {
		return routery.Handled(Kind("answer"), Reason("fallback"), "remote"), nil
	})
	router, err := table.Build()
	if err != nil {
		panic(err)
	}
	result, err := router.Dispatch(context.Background(), Request{Destination: "local"})
	if err != nil {
		panic(err)
	}
	fmt.Println(result.Kind, result.Reason, result.Payload)
	// Output: answer local hello
}

func ExampleRouteTable_callerTypes() {
	type WorkID uint64
	type Work struct {
		ID   WorkID
		Size int
	}
	type Disposition uint8
	type Cause uint8
	type Answer struct {
		ID       WorkID
		Accepted int
	}
	table := routery.NewRouteTable[Work, Disposition, Cause, Answer]()
	table.Route(
		"work",
		0,
		nil,
		func(call routery.RouteCall[Work]) (routery.RouteResult[Disposition, Cause, Answer], error) {
			return routery.Handled(
				Disposition(1),
				Cause(0),
				Answer{ID: call.Request.ID, Accepted: call.Request.Size},
			), nil
		},
	)
	router, err := table.Build()
	if err != nil {
		panic(err)
	}
	result, err := router.Dispatch(context.Background(), Work{ID: 101, Size: 2})
	if err != nil {
		panic(err)
	}
	fmt.Println(result.Payload.ID, result.Payload.Accepted)
	// Output: 101 2
}

// The single-threaded host persists one assignment before execution.
type assignment struct {
	id, org, experiment, version string
	group, percent, revision     int
	expires                      time.Time
}
type rolloutCounts struct{ base, pilot int }

func (c *rolloutCounts) total() int { return c.base + c.pilot }
func (c *rolloutCounts) route(percent int) routery.BasicRouteHandler[int, string] {
	return routery.WeightBasedRouter(func(_ context.Context, group int) (int, error) {
		if group < 0 || group >= 100 {
			return 0, errors.New("invalid group")
		}
		return group, nil
	}, percent, func(routery.RouteCall[int]) (routery.BasicRouteResult[string], error) {
		c.pilot++
		return routery.BasicHandled("pilot-v2"), nil
	}, func(routery.RouteCall[int]) (routery.BasicRouteResult[string], error) {
		c.base++
		return routery.BasicHandled("base-v1"), nil
	})
}

type rolloutHost struct {
	org, experiment   string
	percent, revision int
	now               time.Time
	allowed           bool
	operations        map[string]assignment
	calls             rolloutCounts
}

func newRollout(percent int) *rolloutHost {
	return &rolloutHost{
		org:        "org-0",
		experiment: "pilot",
		percent:    percent,
		revision:   1,
		now:        time.Unix(100, 0),
		allowed:    true,
		operations: make(map[string]assignment),
	}
}

func (h *rolloutHost) assign(id string) (assignment, error) {
	digest := routery.FingerprintSHA256([]byte(h.org), []byte(h.experiment))
	prefix, err := strconv.ParseUint(digest[:8], 16, 32)
	if err != nil {
		return assignment{}, err
	}
	group := int(prefix % 100)
	version := "base-v1"
	if group < h.percent {
		version = "pilot-v2"
	}
	return assignment{
		id:         id,
		org:        h.org,
		experiment: h.experiment,
		group:      group,
		percent:    h.percent,
		version:    version,
		revision:   h.revision,
		expires:    h.now.Add(time.Minute),
	}, nil
}

func (h *rolloutHost) run(ctx context.Context, id string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !h.allowed || id == "" || h.org == "" || h.experiment == "" {
		return "", errors.New("not authorized")
	}
	a, ok := h.operations[id]
	if !ok {
		if h.percent < 0 || h.percent > 100 {
			return "", errors.New("invalid percentage")
		}
		var err error
		a, err = h.assign(id)
		if err != nil {
			return "", err
		}
		h.operations[id] = a
	}
	if !h.current(id, a) {
		return "", errors.New("stale assignment")
	}
	result, err := routery.InvokeRouteHandler(ctx, a.group, h.calls.route(a.percent))
	return result.Payload, err
}

func (h *rolloutHost) current(id string, a assignment) bool {
	if a.id != id || a.org != h.org || a.experiment != h.experiment || a.revision != h.revision ||
		!h.now.Before(a.expires) ||
		a.percent < 0 ||
		a.percent > 100 {
		return false
	}
	if a.group < a.percent {
		return a.version == "pilot-v2"
	}
	return a.version == "base-v1"
}

func ExampleWeightBasedRouter_rollout() {
	// Arrange.
	host := newRollout(25)
	initial, err := host.run(context.Background(), "first")
	if err != nil {
		return
	}
	// Act. Restore the trusted journal with a zero rollout for new work.
	restarted := newRollout(0)
	restarted.operations = maps.Clone(host.operations)
	resumed, oldErr := restarted.run(context.Background(), "first")
	fresh, newErr := restarted.run(context.Background(), "second")
	// Assert.
	if oldErr != nil || newErr != nil {
		return
	}
	fmt.Println(host.operations["first"].group, initial, resumed, fresh)
	// Output: 9 pilot-v2 pilot-v2 base-v1
}
