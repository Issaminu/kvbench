package report

import (
	"encoding/json"
	"strings"
	"testing"
)

func logLine(t *testing.T, line LogLine) string {
	t.Helper()
	data, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

func TestImportReadsTheRoundsOfALog(t *testing.T) {
	run := Run{SamplesPerRound: 2, Baseline: "kvlite", Engines: []Engine{{Name: "kvlite"}, {Name: "bbolt"}}}
	round := func(kvlite, bbolt float64) string {
		first, second := sample(0, "read", "kvlite", kvlite), sample(0, "read", "bbolt", bbolt)
		return "[baseline] " + logLine(t, LogLine{Run: &run}) + `{"verdict_case": "x", "ns": 1}` + "\n" + logLine(t, LogLine{Sample: &first}) + "other output\n" + logLine(t, LogLine{Sample: &second})
	}
	third := logLine(t, LogLine{Run: &run})
	log := round(100, 50) + round(120, 70) + third + `{"kvbench_sample": {"mode": "dur`
	dir := t.TempDir()
	if err := Import(strings.NewReader(log), dir); err != nil {
		t.Fatal(err)
	}
	r, err := collect(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if r.CompleteRounds != 2 || r.Run.Rounds != 3 || len(r.Comparisons) != 1 || r.Comparisons[0].BaselineMedian != 110 || r.Comparisons[0].PeerMedian != 60 {
		t.Fatalf("report = %+v", r)
	}
	if err := Import(strings.NewReader(log), dir); err == nil {
		t.Error("a second import changed the results of the first import")
	}
	other := run
	other.Baseline = "bbolt"
	for name, log := range map[string]string{
		"no rounds":        "other output\n",
		"different rounds": round(1, 1) + logLine(t, LogLine{Run: &other}),
		"broken line":      `{"kvbench_sample": {` + "\n" + round(1, 1),
	} {
		if err := Import(strings.NewReader(log), t.TempDir()); err == nil {
			t.Errorf("%s: Import accepted the log", name)
		}
	}
}
