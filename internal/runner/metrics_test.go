package runner

import (
	"testing"

	"github.com/Issaminu/kvbench/internal/plan"
)

func state(commits, primary float64) *snapshot {
	return &snapshot{Counters: map[string]float64{"wal-commits": commits}, Gauges: map[string]float64{"primary-B": primary, "log-B": 1}}
}

func TestComputeMetrics(t *testing.T) {
	p := &plan.Plan{
		Steps: []plan.Step{
			{Kind: plan.StepRun},
			{Kind: plan.StepRun, Flags: plan.StepTimed | plan.StepLatency, First: 0, Count: 4},
			{Kind: plan.StepClose, Flags: plan.StepTimed},
			{Kind: plan.StepSnapshot},
		},
		Ops:  []plan.Op{{Kind: plan.OpDelete}, {Kind: plan.OpGet}, {Kind: plan.OpDelete}, {Kind: plan.OpGet}},
		Info: []plan.StepInfo{{}, {Timer: "main", Label: "delete", Calls: 2, Keys: 2}, {Timer: "close"}, {}},
	}
	steps := []stepResult{
		{Step: 1, Nanoseconds: 1_000, Before: state(5, 100), After: state(9, 300)},
		{Step: 2, Nanoseconds: 70},
		{Step: 3, After: state(0, 200)},
	}
	got, err := computeMetrics(p, "", steps, []int64{10, 1, 30, 2})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]float64{
		"ns/op": 500, "keys/s": 2e6, "wal-commits/op": 2, "close-ns": 70,
		"loaded-persistent-B": 101, "after-delete-primary-B": 300, "peak-primary-B": 300, "final-primary-B": 200,
		"p50-ns": 2, "max-ns": 30, "delete-p50-ns": 10, "get-max-ns": 2,
	} {
		if got[name] != want {
			t.Errorf("%s is %v, want %v", name, got[name], want)
		}
	}
	if got, err := computeMetrics(p, "pass", steps, []int64{10, 1, 30, 2}); err != nil || got["ns/op"] != 1_000 {
		t.Errorf("the time of one pass is %v with error %v, want 1000", got["ns/op"], err)
	}
	if _, err := computeMetrics(p, "", steps[1:], nil); err == nil {
		t.Error("accepted a missing step result")
	}
	if _, err := computeMetrics(p, "", steps, []int64{1}); err == nil {
		t.Error("accepted missing latencies")
	}
}
