package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sample(round int, caseName, engine string, ns float64) Sample {
	return Sample{Round: round, Mode: "durable", Case: caseName, Engine: engine, Metrics: map[string]float64{"ns/op": ns, "keys/s": 1e9 / ns, PeakMemoryMetric: ns * (1 << 20)}}
}

func writeResults(t *testing.T, rounds int, samples []Sample) string {
	t.Helper()
	perRound := 0
	for _, sample := range samples {
		if sample.Round == 1 {
			perRound++
		}
	}
	dir := t.TempDir()
	run, err := json.Marshal(Run{Rounds: rounds, SamplesPerRound: perRound, Baseline: "kvlite", Engines: []Engine{{Name: "bbolt"}, {Name: "kvlite", Version: "v1", Driver: "go", Runtime: "go1"}}})
	if err != nil {
		t.Fatal(err)
	}
	var lines bytes.Buffer
	encoder := json.NewEncoder(&lines)
	for _, sample := range samples {
		if err := encoder.Encode(sample); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string][]byte{RunFile: run, SamplesFile: lines.Bytes()} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestWriteComparesMatchedCases(t *testing.T) {
	dir := writeResults(t, 2, []Sample{
		sample(1, "read", "kvlite", 100), sample(1, "read", "bbolt", 50), sample(1, "scan", "kvlite", 7),
		sample(2, "read", "kvlite", 120), sample(2, "read", "bbolt", 60), sample(2, "scan", "kvlite", 9),
	})
	r, err := collect(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Comparisons) != 1 || r.Comparisons[0].SlowerByPct != 100 || r.Comparisons[0].RangesOverlap {
		t.Fatalf("comparisons = %+v", r.Comparisons)
	}
	var output bytes.Buffer
	if err := Write(dir, "", &output); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| Case | kvlite | bbolt |", "| read | 110.0ns | 55.0ns |", "| scan | 8.0ns |  |", "| read | 110.0 MiB | 55.0 MiB |", "gaps: kvlite slower", "| kvlite | v1 | go (go1) |"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("the report has no %q:\n%s", want, &output)
		}
	}
	for _, name := range []string{"report.json", "report.md", "results.csv", "summary.csv", "comparisons.csv", "metrics.csv"} {
		if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || !strings.Contains(string(data), "bbolt") {
			t.Errorf("%s has no bbolt result: %v", name, err)
		}
	}
}

func TestReportShowsCasesThatAnEngineDoesNotSupport(t *testing.T) {
	r := report{
		Run: Run{Baseline: "kvlite", Rounds: 1, Engines: []Engine{{Name: "kvlite"}, {Name: "pebble"}, {Name: "lmdb"}}, Skipped: []Skip{
			{Mode: "durable", Case: "transaction", Engine: "pebble", Reason: "no transaction"},
			{Mode: "durable", Case: "huge-key", Engine: "kvlite", Reason: "the largest key is 1 bytes"},
			{Mode: "durable", Case: "huge-key", Engine: "pebble", Reason: "the largest key is 1 bytes"},
			{Mode: "durable", Case: "huge-key", Engine: "lmdb", Reason: "the largest key is 1 bytes"},
		}},
		CompleteRounds: 1,
		Results: []result{
			{Mode: "durable", Case: "transaction", Engine: "kvlite", Metric: "ns/op", Median: 10},
			{Mode: "durable", Case: "transaction", Engine: "kvlite", Metric: "wal-B/op", Median: 5},
			{Mode: "durable", Case: "transaction", Engine: "lmdb", Metric: "ns/op", Median: 20},
		},
	}
	text := markdown(r)
	for _, want := range []string{
		"| Case | kvlite | lmdb | pebble |\n| --- | ---: | ---: | ---: |\n| huge-key | — | — | — |\n| transaction | 10.0ns | 20.0ns | — |",
		"| pebble | no transaction | 1 |",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report has no %q:\n%s", want, text)
		}
	}
	header, rows := resultMatrix(r)
	got := fmt.Sprint(header, rows)
	want := "[mode case metric kvlite lmdb pebble] [[durable huge-key ns/op — — —] [durable transaction ns/op 10 20 —] [durable transaction wal-B/op 5  —]]"
	if got != want {
		t.Errorf("results.csv = %s, want %s", got, want)
	}
}

func TestWriteComparesWithSelectedBaseline(t *testing.T) {
	dir := writeResults(t, 1, []Sample{sample(1, "read", "kvlite", 100), sample(1, "read", "bbolt", 50)})
	var output bytes.Buffer
	if err := Write(dir, "bbolt", &output); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| Case | bbolt | kvlite |", "### bbolt against kvlite", "gaps: bbolt faster"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("the report has no %q:\n%s", want, &output)
		}
	}
	if err := Write(dir, "other", &output); err == nil {
		t.Error("accepted a baseline that is not in the run")
	}
}

func TestOverlappingRangesAreNotClearGaps(t *testing.T) {
	r, err := collect(writeResults(t, 2, []Sample{
		sample(1, "read", "kvlite", 100), sample(1, "read", "bbolt", 105),
		sample(2, "read", "kvlite", 120), sample(2, "read", "bbolt", 115),
	}), "")
	if err != nil || !r.Comparisons[0].RangesOverlap || !strings.Contains(markdown(r), "1 with overlapping ranges") {
		t.Fatalf("comparisons = %+v, error = %v", r.Comparisons, err)
	}
}

func TestStoppedRunReportsItsCompleteRounds(t *testing.T) {
	dir := writeResults(t, 3, []Sample{
		sample(1, "read", "kvlite", 100), sample(1, "read", "bbolt", 200),
		sample(2, "read", "kvlite", 300), sample(2, "read", "bbolt", 200),
		sample(3, "read", "kvlite", 900),
	})
	file, err := os.OpenFile(filepath.Join(dir, SamplesFile), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(`{"round": 3, "mo`); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := collect(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if r.CompleteRounds != 2 || r.Comparisons[0].BaselineMax != 300 || !strings.Contains(markdown(r), "after 2 of 3 rounds") {
		t.Fatalf("report has %d rounds and comparisons %+v", r.CompleteRounds, r.Comparisons)
	}
	if _, err := collect(writeResults(t, 2, nil), ""); err == nil {
		t.Fatal("accepted a run without samples")
	}
}

func TestProfileReport(t *testing.T) {
	dir := t.TempDir()
	caseDir := filepath.Join(dir, ProfileDir, "0001")
	if err := os.MkdirAll(caseDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := WriteProfileIndex(dir, []ProfileEntry{{ID: "0001", Mode: "durable", Case: "read", Engine: "kvlite", Repeats: 3}}); err != nil {
		t.Fatal(err)
	}
	writeSummary := func(cpu float64) {
		data := fmt.Sprintf(`{"cpu_ms": %v, "cpu_self": [{"function": "kvlite.Get", "per_run": "2ms", "percent": "50.00%%"}]}`, cpu)
		if err := os.WriteFile(filepath.Join(caseDir, ProfileSummaryFile), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeSummary(300)
	r := report{
		Run:         Run{Baseline: "kvlite"},
		Results:     []result{{Mode: "durable", Case: "read", Engine: "kvlite", Metric: "ns/op", Median: 42}},
		Comparisons: []comparison{{Mode: "durable", Case: "read", Peer: "bbolt", SlowerByPct: 30}},
	}
	profiles, err := readProfiles(dir, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 || profiles[0].Summary.CPUSelf[0].PerRun != "2ms" || !profiles[0].LimitedCPU || profiles[0].MedianNSPerOp != 42 || len(profiles[0].PeerGaps) != 1 {
		t.Fatalf("profiles = %+v", profiles)
	}
	r.Profiles = profiles
	if text := markdown(r); !strings.Contains(text, "kvlite.Get (2ms, 50.00%)") || !strings.Contains(text, "+30.0% vs bbolt") || !strings.Contains(text, "300ms (limited)") {
		t.Fatalf("profile summary = %q", text)
	}
	writeSummary(30)
	profiles, err = readProfiles(dir, r)
	if err != nil || !profiles[0].SparseCPU || strings.Contains(markdown(report{Run: Run{Baseline: "kvlite"}, Profiles: profiles}), "kvlite.Get (2ms") {
		t.Fatalf("sparse profile = %+v, error = %v", profiles, err)
	}
	r.Results = nil
	if _, err := readProfiles(dir, r); err == nil {
		t.Fatal("accepted a profile without a result")
	}
}

func TestProfileLeadsStayShort(t *testing.T) {
	var profiles []caseProfile
	for i := range 12 {
		profiles = append(profiles, caseProfile{
			ProfileEntry: ProfileEntry{ID: fmt.Sprintf("%04d", i+1), Mode: "durable", Case: fmt.Sprintf("case-%d", i), Engine: "kvlite"},
			Summary:      profileSummary{CPUMilliseconds: float64(1000 + i)}, PeerGaps: []peerGap{{Peer: "bbolt", SlowerByPct: 20}},
		})
	}
	text := markdown(report{Run: Run{Baseline: "kvlite"}, Profiles: profiles})
	if strings.Count(text, "[profiles](profiles/") != 5 || !strings.Contains(text, "case-11") || strings.Contains(text, "case-0") {
		t.Fatalf("profile leads = %q", text)
	}
}
