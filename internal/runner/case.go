package runner

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Issaminu/kvbench/internal/plan"
	"github.com/Issaminu/kvbench/internal/report"
	"github.com/Issaminu/kvbench/internal/suite"
)

// processTimeout stops a driver that makes no progress.
const processTimeout = 10 * time.Minute

// compiledCase is one case in one durability mode. Its plan files are the same for every engine and round.
type compiledCase struct {
	suite.Case
	Mode      string
	plans     []*plan.Plan
	planPaths []string

	operations map[plan.OpKind]bool // Operations that an engine must support.
	longestKey int
}

// compileCase writes the plan files of one case to dir.
func compileCase(c suite.Case, mode, dir string) (*compiledCase, error) {
	plans, err := plan.Compile(c, mode)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	compiled := &compiledCase{Case: c, Mode: mode, plans: plans, operations: make(map[plan.OpKind]bool)}
	for number, p := range plans {
		data, err := p.Encode()
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, fmt.Sprintf("%d.plan", number))
		if err := os.WriteFile(path, data, 0600); err != nil {
			return nil, err
		}
		compiled.planPaths = append(compiled.planPaths, path)
	}
	return compiled, nil
}

// supportedBy reports whether engine has every operation of the case. The reason is empty for a supported case.
func (c *compiledCase) supportedBy(engine *Engine) (bool, string) {
	var missing []string
	for _, operation := range slices.Sorted(maps.Keys(c.operations)) {
		if !slices.Contains(engine.Operations, operation.String()) {
			missing = append(missing, operation.String())
		}
	}
	if len(missing) > 0 {
		return false, "no " + strings.Join(missing, ", ")
	}
	if engine.MaxKeyBytes > 0 && c.longestKey > engine.MaxKeyBytes {
		return false, fmt.Sprintf("the largest key is %d bytes", engine.MaxKeyBytes)
	}
	return true, ""
}

// snapshot is the state of the counters and sizes at one moment.
type snapshot struct {
	Counters map[string]float64 `json:"counters"`
	Gauges   map[string]float64 `json:"gauges"`
}

type stepResult struct {
	Step        int       `json:"step"`
	Nanoseconds int64     `json:"nanoseconds"`
	Before      *snapshot `json:"before"`
	After       *snapshot `json:"after"`
}

// run replays the plans of c on engine in a new directory below dataRoot, and returns the metrics.
// settings holds the limits of the engine. launcher is an optional command that starts the driver, for example a tool that sets a fixed sync time.
func (c *compiledCase) run(ctx context.Context, engine *Engine, dataRoot string, settings suite.Settings, launcher, profileDir string) (metrics map[string]float64, err error) {
	workDir, err := os.MkdirTemp(dataRoot, "run-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(workDir)) }()
	dataDir := filepath.Join(workDir, "data")
	if err := os.Mkdir(dataDir, 0700); err != nil {
		return nil, err
	}
	resultPath, latencyPath := filepath.Join(workDir, "result.json"), filepath.Join(workDir, "latencies")
	for number, p := range c.plans {
		args := []string{"--engine", engine.Name, "--plan", c.planPaths[number], "--data", dataDir, "--result", resultPath, "--latencies", latencyPath}
		args = append(args, settings.Args()...)
		if profileDir != "" && !p.Crashes {
			args = append(args, "--profile", profileDir)
		}
		if err := runDriver(ctx, engine.Driver.Binary, launcher, args, p.Crashes); err != nil {
			return nil, fmt.Errorf("%s: %s: %s: %w", engine.Name, c.Mode, c.Name, err)
		}
		if p.Crashes {
			// Linux can release the file locks of a killed process some milliseconds after it ends.
			// Wait for them here, so a timed open measures recovery and not one lock retry of the engine.
			if err := waitForReleasedFileLocks(dataDir, 5*time.Second); err != nil {
				return nil, err
			}
		}
	}
	data, err := os.ReadFile(resultPath)
	if err != nil {
		return nil, err
	}
	var result struct {
		Steps           []stepResult `json:"steps"`
		PeakMemoryBytes float64      `json:"peak_memory_bytes"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	latencies, err := readLatencies(latencyPath)
	if err != nil {
		return nil, err
	}
	metrics, err = computeMetrics(c.plans[len(c.plans)-1], c.Unit, result.Steps, latencies)
	if err == nil && result.PeakMemoryBytes > 0 {
		metrics[report.PeakMemoryMetric] = result.PeakMemoryBytes
	}
	return metrics, err
}

func runDriver(ctx context.Context, binary, launcher string, args []string, crashes bool) error {
	ctx, cancel := context.WithTimeout(ctx, processTimeout)
	defer cancel()
	if launcher != "" {
		args = append([]string{binary}, args...)
		binary = launcher
	}
	var output bytes.Buffer
	command := exec.CommandContext(ctx, binary, args...)
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("the driver was stopped: %w", ctx.Err())
	}
	if crashes {
		// A normal error exit has a code. A killed process has the code -1.
		if err == nil || command.ProcessState == nil || command.ProcessState.ExitCode() != -1 {
			return fmt.Errorf("the driver did not kill itself: %v\n%s", err, &output)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w\n%s", err, &output)
	}
	return nil
}

func readLatencies(path string) ([]int64, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	latencies := make([]int64, len(data)/8)
	for i := range latencies {
		latencies[i] = int64(binary.LittleEndian.Uint64(data[i*8:]))
	}
	return latencies, nil
}
