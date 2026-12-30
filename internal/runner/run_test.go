package runner

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Issaminu/kvbench/benchmarks"
	"github.com/Issaminu/kvbench/internal/plan"
	"github.com/Issaminu/kvbench/internal/report"
	"github.com/Issaminu/kvbench/internal/suite"
)

const driversDir = "../../drivers"

// TestRunWritesSamplesProfilesAndReport uses the smallest scale, so it checks the files and not the times.
func TestRunWritesSamplesProfilesAndReport(t *testing.T) {
	cases, err := suite.Select(benchmarks.Files, "test", "all")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := suite.ReadSettings(benchmarks.Files)
	if err != nil {
		t.Fatal(err)
	}
	options := Options{
		DriversDir: driversDir, DataDir: t.TempDir(), ResultsDir: t.TempDir(), Scale: "test", Workload: "all",
		Case: "delete/read-after-delete", Engines: []string{"kvlite", "bbolt", "lmdb", "redb"}, Settings: settings,
		Rounds: 2, WarmupRounds: 1, ProfileEngines: []string{"kvlite"}, ProfileRepeats: 2, Baseline: "bbolt",
	}
	if err := Run(t.Context(), cases, options, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), cases, options, io.Discard); err == nil {
		t.Error("a second run changed the results of the first run")
	}
	var text strings.Builder
	if err := report.Write(options.ResultsDir, "", &text); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "delete/read-after-delete") || !strings.Contains(text.String(), "bbolt against kvlite") {
		t.Errorf("the report is incomplete:\n%s", &text)
	}
	metrics, err := os.ReadFile(filepath.Join(options.ResultsDir, "metrics.csv"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ns/op", "get-p99-ns", "delete-p50-ns", "wal-commits/op", "peak-persistent-B"}
	if runtime.GOOS == "linux" {
		want = append(want, report.PeakMemoryMetric)
	}
	for _, metric := range want {
		if !strings.Contains(string(metrics), ","+metric+",") {
			t.Errorf("metrics.csv has no %s", metric)
		}
	}
	for _, name := range []string{"cpu-top.txt", "alloc-cum.txt", "sync-top.txt", report.ProfileSummaryFile, "2/trace.out", "../driver-go"} {
		if info, err := os.Stat(filepath.Join(options.ResultsDir, report.ProfileDir, "0001", name)); err != nil || info.Size() == 0 {
			t.Errorf("profile file %s: %v", name, err)
		}
	}
	if left, err := os.ReadDir(options.DataDir); err != nil || len(left) != 0 {
		t.Errorf("the run left %d entries in the data directory: %v", len(left), err)
	}
}

// TestDriversReportWrongResults changes the expected results of a plan. A driver that ignores its checks would pass.
func TestDriversReportWrongResults(t *testing.T) {
	// One engine of each replay program. The C++ driver has the same replay as the C driver.
	names := []string{"kvlite", "lmdb", "redb"}
	if err := exec.Command("java", "-version").Run(); err == nil {
		names = append(names, "h2-mvstore")
	} else {
		t.Log("this machine has no Java, so the test does not include h2-mvstore")
	}
	engines, err := BuildEngines(t.Context(), driversDir, t.TempDir(), names)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := suite.ReadSettings(benchmarks.Files)
	if err != nil {
		t.Fatal(err)
	}
	c := suite.Case{Name: "test", Load: &suite.Load{Records: 20, Value: 32}, Steps: []suite.Step{{Op: "get", Calls: 20, Time: "main"}}}
	for name, change := range map[string]func(*plan.Plan){
		"none":           func(*plan.Plan) {},
		"checksum":       func(p *plan.Plan) { p.Steps[4].Checksum++ },
		"entries":        func(p *plan.Plan) { p.Steps[4].Entries++ },
		"final value":    func(p *plan.Plan) { p.Items[len(p.Items)-1].ValueOffset++ },
		"missing record": func(p *plan.Plan) { p.Steps[5].Count-- },
	} {
		t.Run(name, func(t *testing.T) {
			compiled, err := compileCase(c, suite.Durable, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			change(compiled.plans[0])
			data, err := compiled.plans[0].Encode()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(compiled.planPaths[0], data, 0600); err != nil {
				t.Fatal(err)
			}
			for _, engine := range engines {
				if _, err = compiled.run(t.Context(), engine, t.TempDir(), settings, "", ""); (err == nil) != (name == "none") {
					t.Errorf("%s: error is %v", engine.Name, err)
				}
			}
		})
	}
}
