package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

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
	return measureRound(ctx, selected, engines, round, options, func(sample report.Sample) error {
		verdictCase := struct {
			Name        string  `json:"verdict_case"`
			Nanoseconds float64 `json:"ns"`
		}{sample.Engine + "/" + sample.Mode + "/" + sample.Case, sample.Metrics["ns/op"]}
		if verdictCase.Nanoseconds > 0 {
			if err := encoder.Encode(verdictCase); err != nil {
				return err
			}
		}
		return encoder.Encode(report.LogLine{Sample: &sample})
	})
}
