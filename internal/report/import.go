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
)

// LogLine is one line in the output of a round. It has a run or a sample.
type LogLine struct {
	Run    *Run    `json:"kvbench_run,omitempty"`
	Sample *Sample `json:"kvbench_sample,omitempty"`
}

// Import reads the output of all rounds from log, and writes run.json and samples.jsonl to dir.
// Each line can have a prefix, and Import ignores all other lines.
// All rounds must have the same cases and engines.
func Import(log io.Reader, dir string) (err error) {
	if _, err := os.Stat(filepath.Join(dir, RunFile)); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s already has the results of a run: select a new directory", dir)
	}
	var run *Run
	var samples bytes.Buffer
	encoder := json.NewEncoder(&samples)
	rounds := 0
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
				if run != nil && !reflect.DeepEqual(run, line.Run) {
					return errors.New("the rounds have different cases or engines")
				}
				run = line.Run
				rounds++
			case line.Sample != nil:
				if run == nil {
					return errors.New("the log has a sample before the description of its round")
				}
				line.Sample.Round = rounds
				if err := encoder.Encode(line.Sample); err != nil {
					return err
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	if run == nil {
		return errors.New("the log has no round of kvbench")
	}
	run.Rounds = rounds
	data, err := json.MarshalIndent(run, "", "  ")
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
