package model_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/skosovsky/routery"
	"github.com/skosovsky/routery/policy"
	"github.com/skosovsky/routery/policy/model"
)

type replica = policy.Candidate[string, string, model.Descriptor[string]]
type request = policy.Evaluation[model.Request[string]]
type affinity = policy.Affinity[string, string, model.Descriptor[string]]
type selector = policy.Selector[model.Request[string], string, string, model.Descriptor[string], model.Reason]

func TestLoadSnapshot(t *testing.T) {
	// Arrange.
	e := snapshotRequest()
	c := []replica{endpoint("idle", true), endpoint("second", false), endpoint("third", false)}
	var ranked []string
	s := loadSelector(e.Now, func(key string) { ranked = append(ranked, key) })
	// Act.
	result, trace, err := s.SelectWithTrace(t.Context(), e, c, affinity{})
	// Assert.
	if err != nil || result.Binding.Branch != "second" || !slices.Equal(ranked, []string{"second", "third"}) ||
		result.Explanation[0].Reason != model.DataPolicyMismatch || trace.Rows[0].HasScore || trace.Rows[1].Score != -2 || trace.Rows[2].Score != -5 {
		t.Fatal("incorrect load policy")
	}
	e.Now = e.Now.Add(time.Minute)
	expired, err := s.Select(t.Context(), e, c, affinity{})
	if !errors.Is(err, model.ErrEstimateUnavailable) || expired.Status == policy.Selected {
		t.Fatal("expired load treated as zero")
	}
}

func TestPerformanceRegime(t *testing.T) {
	for _, name := range []string{"missing", "unit", "cache", "percentile", "samples", "window", "version", "stale"} {
		t.Run(name, func(t *testing.T) {
			// Arrange.
			e, c := latencyFacts()
			metrics := c[1].Descriptor.Estimates.Performance
			v := metrics[model.FirstFragment]
			switch name {
			case "unit":
				v.Unit = "seconds"
			case "cache":
				v.CacheRegime = "warm"
			case "percentile":
				v.Percentile = 50
			case "samples":
				v.Measurement.Samples = 1
			case "window":
				v.Measurement.Window = time.Hour
			case "version":
				v.Measurement.Identity = "old"
			case "stale":
				v.Measurement.ValidUntil = e.Now
			}
			metrics[model.FirstFragment] = v
			if name == "missing" {
				delete(metrics, model.FirstFragment)
			}
			// Act.
			result, err := latencySelector(model.FirstFragment).Select(t.Context(), e, c, affinity{})
			// Assert.
			if !errors.Is(err, model.ErrEstimateUnavailable) || result.Status == policy.Selected {
				t.Fatal("incomparable metric")
			}
		})
	}
}

func snapshotRequest() request {
	return request{
		Now:   time.Unix(100, 0),
		Input: model.Request[string]{Policy: "load-v1", Task: "report", AllowRetention: false},
		References: policy.References{
			Input:      "report-v1",
			Candidates: "pool-v1",
			Policy:     "load-v1",
			Estimates:  "load-snapshot-v1",
		},
	}
}
func endpoint(key string, retains bool) replica {
	return replica{
		Key:         key,
		Scope:       "tenant",
		Route:       routery.RouteID(key),
		Fingerprint: key + "-v1",
		Descriptor:  model.Descriptor[string]{FreshUntil: time.Unix(100, 0).Add(time.Hour), RetainsData: new(retains)},
	}
}

func loadSelector(observed time.Time, ranked func(string)) selector {
	active := map[string]int{"idle": 0, "second": 2, "third": 5}
	return model.Selector(
		model.Config{Policy: "load-v1", Optional: model.IgnoreOptional},
		func(e request, c replica) (float64, error) {
			count, present := active[c.Key]
			if !present || e.References.Estimates != "load-snapshot-v1" || e.Now.Before(observed) ||
				!e.Now.Before(observed.Add(time.Minute)) {
				return 0, model.ErrEstimateUnavailable
			}
			if ranked != nil {
				ranked(c.Key)
			}
			return -float64(count), nil
		},
	)
}

func ExampleSelector_activeRequests() {
	// Arrange.
	e := snapshotRequest()
	c := []replica{endpoint("idle", true), endpoint("second", false), endpoint("third", false)}
	s := loadSelector(e.Now, nil)
	// Act.
	result, trace, err := s.SelectWithTrace(context.Background(), e, c, affinity{})
	if err != nil || result.Status != policy.Selected {
		return
	}
	e.Now = e.Now.Add(time.Minute)
	_, expired := s.Select(context.Background(), e, c, affinity{})
	// Assert.
	fmt.Println(
		result.Binding.Branch,
		trace.Rows[0].Rejection == policy.DomainRejected,
		errors.Is(expired, model.ErrEstimateUnavailable),
	)
	// Output: second true true
}

func latencyFacts() (request, []replica) {
	e := snapshotRequest()
	version := fmt.Sprintf("latency-v1-%d", model.FirstFragment)
	e.Input.Policy, e.References.Policy, e.References.Estimates = version, version, "p95-v1"
	c := []replica{endpoint("first", false), endpoint("second", false)}
	measure := func(value float64, unit string) model.Performance {
		return model.Performance{
			Value:       value,
			Unit:        unit,
			CacheRegime: "cold",
			Percentile:  95,
			Measurement: model.Measurement{
				Identity:   "p95-v1",
				Source:     "fixture",
				Window:     5 * time.Minute,
				Samples:    100,
				ObservedAt: e.Now,
				ValidUntil: e.Now.Add(time.Minute),
			},
		}
	}
	for i, item := range [][2]float64{{100, 900}, {200, 500}} {
		c[i].Descriptor.Estimates.Performance = map[model.Metric]model.Performance{
			model.FirstFragment: measure(item[0], "ms"), model.FullResponse: measure(item[1], "ms"),
			model.InterFragment: measure(20, "ms"), model.Throughput: measure(50, "tokens/s"),
		}
	}
	return e, c
}

func latencySelector(metric model.Metric) selector {
	version := fmt.Sprintf("latency-v1-%d", metric)
	return model.Selector(
		model.Config{Policy: version, Optional: model.RejectOptional, RequirePerformance: []model.Metric{metric}},
		func(e request, c replica) (float64, error) {
			v := c.Descriptor.Estimates.Performance[metric]
			m := v.Measurement
			if metric != model.FirstFragment && metric != model.FullResponse {
				return 0, model.ErrInvalidConstraints
			}
			if v.Unit != "ms" || v.CacheRegime != "cold" || v.Percentile != 95 || m.Window != 5*time.Minute ||
				m.Samples != 100 ||
				m.Source != "fixture" ||
				m.Identity != e.References.Estimates ||
				m.Identity != "p95-v1" {
				return 0, model.ErrEstimateUnavailable
			}
			return -v.Value, nil
		},
	)
}

func ExampleSelector_latency() {
	// Arrange.
	e, c := latencyFacts()
	for _, metric := range []model.Metric{model.FirstFragment, model.FullResponse} {
		version := fmt.Sprintf("latency-v1-%d", metric)
		e.Input.Policy, e.References.Policy = version, version
		// Act.
		result, trace, err := latencySelector(metric).SelectWithTrace(context.Background(), e, c, affinity{})
		// Assert.
		if err != nil || result.Status != policy.Selected {
			return
		}
		fmt.Println(result.Binding.Branch, trace.Rows[trace.Winner].Score)
	}
	// Output:
	// first -100
	// second -500
}
