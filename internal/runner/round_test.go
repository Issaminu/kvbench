package runner

import (
	"bytes"
	"io"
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
