package runner

import (
	"bytes"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/Issaminu/kvbench/benchmarks"
	"github.com/Issaminu/kvbench/internal/report"
	"github.com/Issaminu/kvbench/internal/suite"
)

// TestRoundsMakeAReport uses the smallest scale, so it checks the output and not the times.
func TestRoundsMakeAReport(t *testing.T) {
	cases, err := suite.Select(benchmarks.Files, "test", "all")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := suite.ReadSettings(benchmarks.Files)
	if err != nil {
		t.Fatal(err)
	}
	built := t.TempDir()
	options := Options{DriversDir: driversDir, DataDir: t.TempDir(), Scale: "test", Workload: "all", Case: "delete/read-after-delete", Mode: suite.Durable, Engines: []string{"kvlite", "bbolt"}, Settings: settings}
	if err := Round(t.Context(), cases, options, built, io.Discard); err == nil {
		t.Fatal("Round accepted a directory without drivers")
	}
	if err := Build(t.Context(), options, built); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	for range 2 {
		if err := Round(t.Context(), cases, options, built, &log); err != nil {
			t.Fatal(err)
		}
	}
	text := log.String()
	first := func(engine string) int {
		return strings.Index(text, `{"verdict_case":"`+engine+`/durable/delete/read-after-delete","ns":`)
	}
	last := func(engine string) int { return strings.LastIndex(text, `{"verdict_case":"`+engine+`/`) }
	if first("kvlite") < 0 || first("kvlite") > first("bbolt") || last("kvlite") < last("bbolt") {
		t.Errorf("the engines do not take turns:\n%s", text)
	}
	results := t.TempDir()
	if err := report.Import(&log, results); err != nil {
		t.Fatal(err)
	}
	var markdown strings.Builder
	if err := report.Write(results, "", &markdown); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(markdown.String(), "2 measured samples per case") {
		t.Errorf("the report is incomplete:\n%s", &markdown)
	}
}

func TestRoundPrintsCasesForVerdict(t *testing.T) {
	cases, err := suite.Select(benchmarks.Files, "test", "all")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := suite.ReadSettings(benchmarks.Files)
	if err != nil {
		t.Fatal(err)
	}
	built := t.TempDir()
	options := Options{DriversDir: driversDir, DataDir: t.TempDir(), Scale: "test", Workload: "all", Mode: suite.Durable, Settings: settings}
	round := func(name string, engines ...string) string {
		t.Helper()
		options.Case, options.Engines = name, engines
		if err := Build(t.Context(), options, built); err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		if err := Round(t.Context(), cases, options, built, &log); err != nil {
			t.Fatal(err)
		}
		return log.String()
	}
	const transaction = "transaction/reads=95/writes=5"
	if got := round(transaction, "pebble"); !strings.Contains(got, `{"verdict_case":"durable/`+transaction+`","skipped":"no transaction"}`) {
		t.Errorf("one engine without the operation:\n%s", got)
	}
	got := round(transaction, "kvlite", "pebble")
	if !strings.Contains(got, `{"verdict_case":"pebble/durable/`+transaction+`","skipped":"no transaction"}`) || !strings.Contains(got, `{"verdict_case":"kvlite/durable/`+transaction+`","ns":`) {
		t.Errorf("two engines:\n%s", got)
	}
}

func TestVerdictMetrics(t *testing.T) {
	got := verdictMetrics(map[string]float64{"ns/op": 1, "keys/s": 2, "loaded-persistent-B": 3, report.PeakMemoryMetric: 4, "get-p99-ns": 5, "go-allocs/op": 6, "storage-written-B/op": 7})
	want := map[string]verdictMetric{
		"process-peak-memory": {4, "B", "lower"},
		"get-p99":             {5, "ns", "lower"},
		"go-allocs":           {6, "/op", "lower"},
		"storage-written":     {7, "B/op", "lower"},
	}
	if !maps.Equal(got, want) {
		t.Errorf("metrics = %v, want %v", got, want)
	}
}
