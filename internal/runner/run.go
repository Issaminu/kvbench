package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	"github.com/Issaminu/kvbench/internal/plan"
	"github.com/Issaminu/kvbench/internal/report"
	"github.com/Issaminu/kvbench/internal/suite"
)

// Options selects the work of one benchmark run.
type Options struct {
	DriversDir     string
	DataDir        string // Directory of the measured storage.
	ResultsDir     string
	Scale          string
	Workload       string
	Case           string // One exact case, or empty for all.
	Mode           string // One durability mode, or empty for both.
	Engines        []string
	Settings       suite.Settings // Limits of every engine.
	Rounds         int
	WarmupRounds   int
	ProfileEngines []string
	ProfileRepeats int
	Launcher       string
	Baseline       string // Engine that the report compares with the others. Empty selects kvlite, or the first engine without it.
}

// selectCases compiles the selected cases to plan files below planDir.
func selectCases(cases []suite.Case, options Options, planDir string) ([]*compiledCase, error) {
	var selected []*compiledCase
	for _, c := range cases {
		if options.Case != "" && c.Name != options.Case {
			continue
		}
		for _, mode := range c.Modes {
			if options.Mode != "" && mode != options.Mode {
				continue
			}
			compiled, err := compileCase(c, mode, filepath.Join(planDir, fmt.Sprint(len(selected))))
			if err != nil {
				return nil, err
			}
			compiled.releaseData()
			selected = append(selected, compiled)
		}
	}
	if len(selected) == 0 {
		return nil, errors.New("no case matches the scale, workload, case, and mode")
	}
	return selected, nil
}

// Run measures the selected cases and writes run.json and samples.jsonl to the results directory.
func Run(ctx context.Context, cases []suite.Case, options Options, log io.Writer) (err error) {
	if options.Rounds < 1 || options.WarmupRounds < 0 || options.ProfileRepeats < 1 {
		return errors.New("rounds and profile repeats must be positive")
	}
	for _, name := range options.ProfileEngines {
		if !slices.Contains(options.Engines, name) {
			return fmt.Errorf("profile engine %q is not a selected engine", name)
		}
	}
	if _, err := os.Stat(filepath.Join(options.ResultsDir, report.RunFile)); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s already has the results of a run: select a new directory", options.ResultsDir)
	}
	warnAboutPageSize(options, log)
	toolDir, err := os.MkdirTemp("", "kvbench-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(toolDir)) }()
	if err := errors.Join(os.MkdirAll(options.ResultsDir, 0755), os.MkdirAll(options.DataDir, 0755)); err != nil {
		return err
	}
	engines, err := BuildEngines(ctx, options.DriversDir, toolDir, options.Engines)
	if err != nil {
		return err
	}
	selected, err := selectCases(cases, options, filepath.Join(toolDir, "plans"))
	if err != nil {
		return err
	}
	info, err := describeRun(selected, engines, options)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(options.ResultsDir, report.RunFile), append(data, '\n'), 0644); err != nil {
		return err
	}
	output, err := os.Create(filepath.Join(options.ResultsDir, report.SamplesFile))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, output.Close()) }()
	encoder := json.NewEncoder(output)
	for round := range options.WarmupRounds + options.Rounds {
		measured := round - options.WarmupRounds
		name := fmt.Sprintf("Measured round %d of %d", measured+1, options.Rounds)
		if measured < 0 {
			name = fmt.Sprintf("Warm-up round %d of %d", round+1, options.WarmupRounds)
		}
		fmt.Fprintln(log, name)
		err := measureRound(ctx, selected, engines, round, options, func(sample report.Sample) error {
			if measured < 0 {
				return nil
			}
			sample.Round = measured + 1
			fmt.Fprintf(log, "%s %s %s %.1f ns/op\n", sample.Mode, sample.Case, sample.Engine, sample.Metrics["ns/op"])
			return encoder.Encode(sample)
		})
		if err != nil {
			return err
		}
	}
	if len(options.ProfileEngines) == 0 {
		return nil
	}
	return profileCases(ctx, selected, engines, options, log)
}

func warnAboutPageSize(options Options, log io.Writer) {
	if os.Getpagesize() != options.Settings.PageBytes {
		fmt.Fprintf(log, "Warning: kvlite uses the page size of this system, %d bytes, and the other engines use %d bytes\n", os.Getpagesize(), options.Settings.PageBytes)
	}
}

// describeRun returns the content of run.json: the options, the engines, and the cases that an engine does not support.
func describeRun(selected []*compiledCase, engines []*Engine, options Options) (report.Run, error) {
	baseline := options.Baseline
	if baseline == "" {
		baseline = options.Engines[0]
		if slices.Contains(options.Engines, "kvlite") {
			baseline = "kvlite"
		}
	}
	if !slices.Contains(options.Engines, baseline) {
		return report.Run{}, fmt.Errorf("baseline %q is not a selected engine", baseline)
	}
	info := report.Run{Scale: options.Scale, Workload: options.Workload, Case: options.Case, Rounds: options.Rounds, WarmupRounds: options.WarmupRounds, Settings: options.Settings, Launcher: options.Launcher, Baseline: baseline}
	for _, engine := range engines {
		info.Engines = append(info.Engines, report.Engine{Name: engine.Name, Version: engine.Version, Driver: engine.Driver.Name, Runtime: engine.Driver.Runtime})
	}
	for _, c := range selected {
		for _, engine := range engines {
			if ok, reason := c.supportedBy(engine); ok {
				info.SamplesPerRound++
			} else {
				info.Skipped = append(info.Skipped, report.Skip{Mode: c.Mode, Case: c.Name, Engine: engine.Name, Reason: reason})
			}
		}
	}
	return info, nil
}

// measureRound runs each case one time on each engine that supports it, and gives each sample to record.
func measureRound(ctx context.Context, selected []*compiledCase, engines []*Engine, round int, options Options, record func(report.Sample) error) error {
	for _, c := range order(selected, round) {
		// The engines of one case run one after the other, so a slow change of the machine affects all of them.
		for offset := range engines {
			engine := engines[(round+offset)%len(engines)]
			if ok, _ := c.supportedBy(engine); !ok {
				continue
			}
			metrics, err := c.run(ctx, engine, options.DataDir, options.Settings, options.Launcher, "")
			if err != nil {
				return err
			}
			if err := record(report.Sample{Mode: c.Mode, Case: c.Name, Engine: engine.Name, Metrics: metrics}); err != nil {
				return err
			}
		}
	}
	return nil
}

// order puts the durability modes in the opposite order in each second round.
func order(cases []*compiledCase, round int) []*compiledCase {
	first := suite.Modes[round%2]
	ordered := slices.Clone(cases)
	slices.SortStableFunc(ordered, func(a, b *compiledCase) int {
		switch {
		case a.Mode == b.Mode:
			return 0
		case a.Mode == first:
			return -1
		default:
			return 1
		}
	})
	return ordered
}

// Check runs each case one time on each engine and compares the results with the plan. It reports no times.
func Check(ctx context.Context, cases []suite.Case, options Options, log io.Writer) (err error) {
	toolDir, err := os.MkdirTemp("", "kvbench-check-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(toolDir)) }()
	engines, err := BuildEngines(ctx, options.DriversDir, toolDir, options.Engines)
	if err != nil {
		return err
	}
	selected, err := selectCases(cases, options, filepath.Join(toolDir, "plans"))
	if err != nil {
		return err
	}
	// The checks do not measure time, so they can share the machine. Half of the processors stay free for other work.
	workers := make(chan struct{}, max(1, runtime.NumCPU()/2))
	var failures []error
	for _, engine := range engines {
		errorsByCase := make([]error, len(selected))
		skipped := 0
		reasons := make(map[string]int)
		var running sync.WaitGroup
		for index, c := range selected {
			if ok, reason := c.supportedBy(engine); !ok {
				skipped++
				reasons[reason]++
				continue
			}
			workers <- struct{}{}
			running.Go(func() {
				defer func() { <-workers }()
				_, errorsByCase[index] = c.run(ctx, engine, toolDir, options.Settings, options.Launcher, "")
			})
		}
		running.Wait()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		failed := slices.DeleteFunc(errorsByCase, func(err error) bool { return err == nil })
		failures = append(failures, failed...)
		supported := len(selected) - skipped
		fmt.Fprintf(log, "%s: %d of %d cases passed, %d not supported\n", engine.Name, supported-len(failed), supported, skipped)
		for _, reason := range slices.Sorted(maps.Keys(reasons)) {
			fmt.Fprintf(log, "  %d cases: %s\n", reasons[reason], reason)
		}
	}
	return errors.Join(failures...)
}

// releaseData frees the parts of the plans that are only in the plan files now.
func (c *compiledCase) releaseData() {
	for _, p := range c.plans {
		operations, longestKey := p.Operations()
		maps.Copy(c.operations, operations)
		c.longestKey = max(c.longestKey, longestKey)
		p.Items, p.Blob = nil, nil
		if !slices.ContainsFunc(p.Steps, func(step plan.Step) bool { return step.Flags&plan.StepLatency != 0 }) {
			p.Ops = nil
		}
	}
}
