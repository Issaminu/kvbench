package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Issaminu/kvbench/internal/plan"
	"github.com/Issaminu/kvbench/internal/report"
	"github.com/Issaminu/kvbench/internal/suite"
)

// roundFile counts the rounds that used a directory of built drivers.
const roundFile = "round"

// Build builds the drivers of the selected engines in dir for later calls of Round.
func Build(ctx context.Context, options Options, dir string) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, roundFile), []byte("0"), 0644); err != nil {
		return err
	}
	_, err := BuildEngines(ctx, options.DriversDir, dir, options.Engines)
	return err
}

// Round measures each selected case one time with the drivers that Build made in dir.
// An external tool, such as Verdict, starts it again for each round and keeps the output.
// The output has the format of report.Import, and one line for each case in the format of Verdict.
func Round(ctx context.Context, cases []suite.Case, options Options, dir string, output io.Writer) (err error) {
	counter := filepath.Join(dir, roundFile)
	data, err := os.ReadFile(counter)
	if err != nil {
		return fmt.Errorf("build the drivers first: %w", err)
	}
	round, err := strconv.Atoi(string(data))
	if err != nil {
		return fmt.Errorf("%s: %w", counter, err)
	}
	if err := os.WriteFile(counter, []byte(strconv.Itoa(round+1)), 0644); err != nil {
		return err
	}
	if err := os.MkdirAll(options.DataDir, 0755); err != nil {
		return err
	}
	planDir, err := os.MkdirTemp("", "kvbench-round-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(planDir)) }()
	engines, err := loadEngines(ctx, options.DriversDir, dir, options.Engines, false)
	if err != nil {
		return err
	}
	selected, err := selectCases(cases, options, planDir)
	if err != nil {
		return err
	}
	info, err := describeRun(selected, engines, options)
	if err != nil {
		return err
	}
	warnAboutPageSize(options, output)
	encoder := json.NewEncoder(output)
	if err := encoder.Encode(report.LogLine{Run: &info}); err != nil {
		return err
	}
	// One engine needs no name in the case, so that Verdict can compare its cases with the cases of another engine.
	caseName := func(mode, name, engine string) string {
		if len(engines) == 1 {
			return mode + "/" + name
		}
		return engine + "/" + mode + "/" + name
	}
	// Some cases only check the results. They have no time, so Verdict cannot use them.
	timed := make(map[string]bool)
	for _, c := range selected {
		timed[c.Name] = slices.ContainsFunc(c.plans, func(p *plan.Plan) bool {
			return slices.ContainsFunc(p.Info, func(info plan.StepInfo) bool { return info.Timer == "main" })
		})
	}
	for _, skip := range info.Skipped {
		if !timed[skip.Case] {
			continue
		}
		if err := encoder.Encode(verdictCase{Name: caseName(skip.Mode, skip.Case, skip.Engine), Skipped: skip.Reason}); err != nil {
			return err
		}
	}
	return measureRound(ctx, selected, engines, round, options, func(sample report.Sample) error {
		line := verdictCase{Name: caseName(sample.Mode, sample.Case, sample.Engine), Nanoseconds: sample.Metrics["ns/op"], Metrics: verdictMetrics(sample.Metrics)}
		if timed[sample.Case] {
			if err := encoder.Encode(line); err != nil {
				return err
			}
		}
		return encoder.Encode(report.LogLine{Sample: &sample})
	})
}

// verdictCase is one line in the case format of Verdict.
type verdictCase struct {
	Name        string                   `json:"verdict_case"`
	Nanoseconds float64                  `json:"ns,omitempty"`
	Skipped     string                   `json:"skipped,omitempty"` // Reason why the engine cannot run the case.
	Metrics     map[string]verdictMetric `json:"metrics,omitempty"`
}

type verdictMetric struct {
	Value  float64 `json:"value"`
	Unit   string  `json:"unit"`
	Better string  `json:"better"`
}

// verdictMetrics selects the metrics that a user compares. Verdict accepts at most 16 for each case.
func verdictMetrics(metrics map[string]float64) map[string]verdictMetric {
	selected := make(map[string]verdictMetric)
	for name, value := range metrics {
		switch {
		case name == report.PeakMemoryMetric, name == "final-persistent-B", name == "final-os-allocated-B":
		case name == "storage-written-B/op", name == "write-calls/op", name == "go-alloc-B/op", name == "go-allocs/op":
		case strings.HasSuffix(name, "p50-ns"), strings.HasSuffix(name, "p99-ns"), name == "close-ns", name == "reopen-ns":
		default:
			continue
		}
		unit := ""
		for _, suffix := range []string{"-B/op", "-B", "-ns", "/op"} {
			if short, ok := strings.CutSuffix(name, suffix); ok {
				name, unit = short, strings.TrimPrefix(suffix, "-")
				break
			}
		}
		selected[name] = verdictMetric{Value: value, Unit: unit, Better: "lower"}
	}
	return selected
}
