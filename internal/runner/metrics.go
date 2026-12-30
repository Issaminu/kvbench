package runner

import (
	"errors"
	"fmt"
	"slices"

	"github.com/Issaminu/kvbench/internal/plan"
)

// computeMetrics converts the raw measurements of a driver to the metrics of one sample.
// All drivers use this function, so a metric has the same meaning in each language.
func computeMetrics(p *plan.Plan, unit string, steps []stepResult, latencies []int64) (map[string]float64, error) {
	metrics := make(map[string]float64)
	counters := make(map[string]float64)
	var mainNanoseconds int64
	calls, keys := 0, 0
	var loaded, last *snapshot
	peak := make(map[string]float64)
	observe := func(s *snapshot) {
		if s == nil || len(s.Gauges) == 0 {
			return
		}
		if primary, ok := s.Gauges["primary-B"]; ok {
			s.Gauges["persistent-B"] = primary + s.Gauges["log-B"]
		}
		for name, value := range s.Gauges {
			peak[name] = max(peak[name], value)
		}
		last = s
	}
	next := 0
	for number, step := range p.Steps {
		timed := step.Flags&plan.StepTimed != 0
		if !timed && step.Kind != plan.StepSnapshot {
			continue
		}
		if next == len(steps) || steps[next].Step != number {
			return nil, fmt.Errorf("the driver gave no result for step %d", number)
		}
		result, info := steps[next], p.Info[number]
		next++
		observe(result.Before)
		if loaded == nil && result.Before != nil && len(result.Before.Gauges) > 0 {
			loaded = result.Before
		}
		observe(result.After)
		if !timed {
			continue
		}
		if info.Timer != "main" {
			metrics[info.Timer+"-ns"] += float64(result.Nanoseconds)
			continue
		}
		mainNanoseconds += result.Nanoseconds
		calls += info.Calls
		keys += info.Keys
		if result.Before != nil && result.After != nil {
			for name, before := range result.Before.Counters {
				// The counters of an engine restart when it opens, so a timed open or close has no engine counters.
				if after, ok := result.After.Counters[name]; ok {
					counters[name] += after - before
				}
			}
		}
		if info.Label != "" && result.After != nil {
			for name, value := range result.After.Gauges {
				metrics["after-"+info.Label+"-"+name] = value
			}
		}
	}
	if next != len(steps) {
		return nil, errors.New("the driver gave results for steps without a timer")
	}
	if mainNanoseconds > 0 {
		operations := float64(calls)
		if unit == "pass" {
			operations = 1
		}
		metrics["ns/op"] = float64(mainNanoseconds) / operations
		if keys > 0 {
			metrics["keys/s"] = float64(keys) / (float64(mainNanoseconds) / 1e9)
		}
		for name, value := range counters {
			metrics[name+"/op"] = value / operations
		}
	}
	if last != nil {
		for name, value := range last.Gauges {
			metrics["final-"+name] = value
			metrics["peak-"+name] = peak[name]
		}
	}
	if loaded != nil {
		for name, value := range loaded.Gauges {
			metrics["loaded-"+name] = value
		}
	}
	return metrics, addLatencies(metrics, p, latencies)
}

// addLatencies adds the percentiles of all calls. If the step has more than one kind of call, it adds each kind too.
func addLatencies(metrics map[string]float64, p *plan.Plan, latencies []int64) error {
	index := slices.IndexFunc(p.Steps, func(step plan.Step) bool { return step.Flags&plan.StepLatency != 0 })
	if index < 0 {
		return nil
	}
	step := p.Steps[index]
	if len(latencies) != int(step.Count) {
		return fmt.Errorf("the driver gave %d latencies, want %d", len(latencies), step.Count)
	}
	kinds := make(map[plan.OpKind][]int64)
	for i, latency := range latencies {
		kind := p.Ops[int(step.First)+i].Kind
		kinds[kind] = append(kinds[kind], latency)
	}
	addPercentiles(metrics, "", latencies)
	if len(kinds) > 1 {
		for kind, latencies := range kinds {
			addPercentiles(metrics, kind.String()+"-", latencies)
		}
	}
	return nil
}

func addPercentiles(metrics map[string]float64, prefix string, latencies []int64) {
	slices.Sort(latencies)
	for _, percent := range []int{50, 95, 99} {
		position := (len(latencies)*percent + 99) / 100
		metrics[fmt.Sprintf("%sp%d-ns", prefix, percent)] = float64(latencies[max(1, position)-1])
	}
	metrics[prefix+"max-ns"] = float64(latencies[len(latencies)-1])
}
