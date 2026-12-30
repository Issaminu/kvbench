package report

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
)

// LogLine is one line in the output of a round. It has a run or a sample.
type LogLine struct {
	Run    *Run    `json:"kvbench_run,omitempty"`
	Sample *Sample `json:"kvbench_sample,omitempty"`
}

// Import reads the output of all rounds from log, and writes run.json and samples.jsonl to dir.
// Each line can have a prefix, and Import ignores all other lines.
// The engines can run together, or in separate processes that each print their own rounds.
// All rounds must have the same settings and cases.
func Import(log io.Reader, dir string) (err error) {
	if _, err := os.Stat(filepath.Join(dir, RunFile)); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s already has the results of a run: select a new directory", dir)
	}
	var groups []*Run // One for each process, with its number of rounds.
	var current *Run
	var samples bytes.Buffer
	encoder := json.NewEncoder(&samples)
	lines := bufio.NewReader(log)
	for {
		text, readErr := lines.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if start := bytes.Index(text, []byte(`{"kvbench_`)); start >= 0 {
			var line LogLine
			if err := json.Unmarshal(text[start:], &line); err != nil {
				// A stopped run can end in the middle of a line.
				if errors.Is(readErr, io.EOF) {
					break
				}
				return fmt.Errorf("log line %q: %w", text, err)
			}
			switch {
			case line.Run != nil:
				if current, err = findGroup(&groups, line.Run); err != nil {
					return err
				}
				current.Rounds++
			case line.Sample != nil:
				if current == nil {
					return errors.New("the log has a sample before the description of its round")
				}
				line.Sample.Round = current.Rounds
				if err := encoder.Encode(line.Sample); err != nil {
					return err
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	if len(groups) == 0 {
		return errors.New("the log has no round of kvbench")
	}
	data, err := json.MarshalIndent(join(groups), "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	return errors.Join(
		os.WriteFile(filepath.Join(dir, RunFile), append(data, '\n'), 0644),
		os.WriteFile(filepath.Join(dir, SamplesFile), samples.Bytes(), 0644),
	)
}

// findGroup returns the group with the engines of run, and adds a new group if there is none.
func findGroup(groups *[]*Run, run *Run) (*Run, error) {
	// These fields can differ between the groups.
	shared := func(run Run) Run {
		run.Engines, run.Baseline, run.Skipped, run.SamplesPerRound, run.Rounds = nil, "", nil, 0, 0
		return run
	}
	for _, group := range *groups {
		run.Rounds = group.Rounds
		if reflect.DeepEqual(group, run) {
			return group, nil
		}
		sameEngine := slices.ContainsFunc(run.Engines, func(engine Engine) bool {
			return slices.ContainsFunc(group.Engines, func(other Engine) bool { return other.Name == engine.Name })
		})
		if sameEngine || !reflect.DeepEqual(shared(*group), shared(*run)) {
			return nil, errors.New("the rounds have different settings, cases, or engines")
		}
	}
	run.Rounds = 0
	*groups = append(*groups, run)
	return run, nil
}

// join makes one run from the groups. The baseline is kvlite, or the baseline of the first group without it.
func join(groups []*Run) Run {
	run := *groups[0]
	for _, group := range groups[1:] {
		run.Engines = append(run.Engines, group.Engines...)
		run.Skipped = append(run.Skipped, group.Skipped...)
		run.SamplesPerRound += group.SamplesPerRound
		run.Rounds = max(run.Rounds, group.Rounds)
		if group.Baseline == "kvlite" {
			run.Baseline = group.Baseline
		}
	}
	return run
}
