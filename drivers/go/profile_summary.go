package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// maximumTraceBytes is the largest trace that gets wait views. The conversion can need many times this size in memory.
const maximumTraceBytes = 256 << 20

// hotFunctions is the number of functions in each list of the summary.
const hotFunctions = 3

// profileSummary is the summary.json file that docs/driver-protocol.md defines.
type profileSummary struct {
	CPUMilliseconds float64       `json:"cpu_ms"`
	CPUSelf         []hotFunction `json:"cpu_self"`
	CPUTotal        []hotFunction `json:"cpu_total"`
	AllocSelf       []hotFunction `json:"alloc_self"`
	AllocTotal      []hotFunction `json:"alloc_total"`
}

type hotFunction struct {
	Function string `json:"function"`
	PerRun   string `json:"per_run"`
	Percent  string `json:"percent"`
}

// functionPrefixes gives the function names of each engine, with the short name for the report.
var functionPrefixes = map[EngineKind][][2]string{
	EngineKVLite: {{"github.com/Issaminu/kvlite.", "kvlite."}, {"github.com/Issaminu/kvlite/", "kvlite/"}},
	EnginePebble: {{"github.com/cockroachdb/pebble/v2.", "pebble."}, {"github.com/cockroachdb/pebble/v2/", "pebble/"}},
	EngineBadger: {{"github.com/dgraph-io/badger/v4.", "badger."}, {"github.com/dgraph-io/badger/v4/", "badger/"}, {"github.com/dgraph-io/ristretto/", "ristretto/"}},
	EngineBBolt:  {{"go.etcd.io/bbolt.", "bbolt."}, {"go.etcd.io/bbolt/", "bbolt/"}},
}

// summarizeProfiles merges the profiles in dir/1, dir/2, and so on. It writes text views and summary.json to dir.
func summarizeProfiles(dir string, engine EngineKind) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	cpu, err := filepath.Glob(filepath.Join(dir, "*", "cpu.pprof"))
	if err != nil {
		return err
	}
	memory, err := filepath.Glob(filepath.Join(dir, "*", "memory.pprof"))
	if err != nil {
		return err
	}
	if len(cpu) == 0 || len(memory) != len(cpu) {
		return fmt.Errorf("%s has %d CPU profiles and %d allocation profiles", dir, len(cpu), len(memory))
	}
	var summary profileSummary
	for _, view := range []struct {
		output     string
		profiles   []string
		options    []string
		cumulative bool
		prefixes   [][2]string // The list has only these functions. Empty selects all functions.
		target     *[]hotFunction
	}{
		{"cpu-top.txt", cpu, []string{"-sample_index=cpu"}, false, functionPrefixes[engine], &summary.CPUSelf},
		{"cpu-cum.txt", cpu, []string{"-sample_index=cpu", "-cum"}, true, functionPrefixes[engine], &summary.CPUTotal},
		{"alloc-top.txt", memory, []string{"-alloc_space"}, false, nil, &summary.AllocSelf},
		{"alloc-cum.txt", memory, []string{"-alloc_space", "-cum"}, true, functionPrefixes[engine], &summary.AllocTotal},
	} {
		args := append([]string{"tool", "pprof", "-top", "-nodecount=0", "-divide_by=" + strconv.Itoa(len(cpu))}, view.options...)
		text, err := writeOutput(filepath.Join(dir, view.output), append(append(args, program), view.profiles...)...)
		if err != nil {
			return err
		}
		*view.target = readTop(text, view.cumulative, view.prefixes)
		if view.output == "cpu-top.txt" {
			if summary.CPUMilliseconds, err = sampledCPU(text, len(cpu)); err != nil {
				return err
			}
		}
	}
	if err := writeWaitViews(dir, program); err != nil {
		return err
	}
	data, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "summary.json"), append(data, '\n'), 0644)
}

// writeWaitViews uses the trace of the first run, because traces cannot be merged.
func writeWaitViews(dir, program string) error {
	trace := filepath.Join(dir, "1", "trace.out")
	info, err := os.Stat(trace)
	if err != nil {
		return err
	}
	if info.Size() > maximumTraceBytes {
		text := fmt.Sprintf("The trace has %d bytes, more than the limit of %d bytes.\n", info.Size(), maximumTraceBytes)
		return os.WriteFile(filepath.Join(dir, "wait-views-skipped.txt"), []byte(text), 0644)
	}
	for _, kind := range []string{"sync", "syscall", "sched"} {
		profile := filepath.Join(dir, kind+".pprof")
		if _, err := writeOutput(profile, "tool", "trace", "-pprof="+kind, trace); err != nil {
			return err
		}
		if _, err := writeOutput(filepath.Join(dir, kind+"-top.txt"), "tool", "pprof", "-top", "-nodecount=15", program, profile); err != nil {
			return err
		}
	}
	return nil
}

// writeOutput writes the output of a go command to path and returns it.
func writeOutput(path string, args ...string) (string, error) {
	output, err := exec.Command("go", args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("%s: %w\n%s", path, err, exit.Stderr)
		}
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return string(output), os.WriteFile(path, output, 0644)
}

// sampledCPU returns the CPU milliseconds of all runs. The text has the mean of the runs.
func sampledCPU(text string, runs int) (float64, error) {
	_, value, _ := strings.Cut(text, "Total samples = ")
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return 0, errors.New("the CPU profile has no total time")
	}
	duration, err := time.ParseDuration(fields[0])
	return float64(duration) * float64(runs) / float64(time.Millisecond), err
}

// readTop returns the first functions of a pprof text view.
func readTop(text string, cumulative bool, prefixes [][2]string) []hotFunction {
	top := []hotFunction{}
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || !strings.HasSuffix(fields[1], "%") || !strings.HasSuffix(fields[4], "%") {
			continue
		}
		name, ok := shortName(strings.Join(fields[5:], " "), prefixes)
		if !ok {
			continue
		}
		function := hotFunction{Function: name, PerRun: fields[0], Percent: fields[1]}
		if cumulative {
			function.PerRun, function.Percent = fields[3], fields[4]
		}
		top = append(top, function)
		if len(top) == hotFunctions {
			break
		}
	}
	return top
}

func shortName(name string, prefixes [][2]string) (string, bool) {
	for _, prefix := range prefixes {
		if after, ok := strings.CutPrefix(name, prefix[0]); ok {
			return prefix[1] + after, true
		}
	}
	return name, len(prefixes) == 0
}
