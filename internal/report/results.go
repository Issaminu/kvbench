package report

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/Issaminu/kvbench/internal/suite"
)

// PeakMemoryMetric is the largest resident memory of the driver process until the end of the timed work.
const PeakMemoryMetric = "process-peak-memory-B"

// Run describes one benchmark run.
type Run struct {
	Scale           string         `json:"scale"`
	Workload        string         `json:"workload"`
	Case            string         `json:"case,omitempty"`
	Rounds          int            `json:"rounds"`
	WarmupRounds    int            `json:"warmup_rounds"`
	SamplesPerRound int            `json:"samples_per_round"`
	Settings        suite.Settings `json:"settings"` // Limits of every engine.
	Launcher        string         `json:"launcher,omitempty"`
	Baseline        string         `json:"baseline"` // Engine that the report compares with each other engine.
	Engines         []Engine       `json:"engines"`
	Skipped         []Skip         `json:"skipped,omitempty"`
}

// Engine describes one measured database and the driver that called it.
type Engine struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Driver  string `json:"driver"`
	Runtime string `json:"runtime"`
}

// Skip is a case that an engine does not support.
type Skip struct {
	Mode   string `json:"mode"`
	Case   string `json:"case"`
	Engine string `json:"engine"`
	Reason string `json:"reason"`
}

// Sample holds the metrics of one driver run.
type Sample struct {
	Round   int                `json:"round"`
	Mode    string             `json:"mode"`
	Case    string             `json:"case"`
	Engine  string             `json:"engine"`
	Metrics map[string]float64 `json:"metrics"`
}

type result struct {
	Mode    string    `json:"mode"`
	Case    string    `json:"case"`
	Engine  string    `json:"engine"`
	Metric  string    `json:"metric"`
	Samples []float64 `json:"samples"`
	Mean    float64   `json:"mean"`
	Median  float64   `json:"median"`
	Min     float64   `json:"min"`
	Max     float64   `json:"max"`
}

type comparison struct {
	Mode           string  `json:"mode"`
	Case           string  `json:"case"`
	Peer           string  `json:"peer"`
	BaselineMedian float64 `json:"baseline_median_ns_per_op"`
	PeerMedian     float64 `json:"peer_median_ns_per_op"`
	BaselineMin    float64 `json:"baseline_min_ns_per_op"`
	BaselineMax    float64 `json:"baseline_max_ns_per_op"`
	PeerMin        float64 `json:"peer_min_ns_per_op"`
	PeerMax        float64 `json:"peer_max_ns_per_op"`
	SlowerByPct    float64 `json:"baseline_slower_by_percent"`
	RangesOverlap  bool    `json:"ranges_overlap"`
}

type report struct {
	Run            Run           `json:"run"`
	CompleteRounds int           `json:"complete_rounds"`
	Results        []result      `json:"results"`
	Comparisons    []comparison  `json:"comparisons"`
	Profiles       []caseProfile `json:"profiles,omitempty"`
}

func readSamples(path string) ([]Sample, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var samples []Sample
	decoder := json.NewDecoder(f)
	for {
		var sample Sample
		err := decoder.Decode(&sample)
		// A stopped run can end in the middle of a line.
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return samples, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: sample %d: %w", path, len(samples)+1, err)
		}
		samples = append(samples, sample)
	}
}

// completeRounds removes the samples of a round that a stopped run did not finish.
// Thus every case has the same number of samples.
func completeRounds(samples []Sample, samplesPerRound int) ([]Sample, int) {
	count := make(map[int]int)
	for _, sample := range samples {
		count[sample.Round]++
	}
	maps.DeleteFunc(count, func(_, samples int) bool { return samples != samplesPerRound })
	samples = slices.DeleteFunc(samples, func(sample Sample) bool { return count[sample.Round] == 0 })
	return samples, len(count)
}

// collect reads the results in dir. An empty baseline selects the baseline of the run.
func collect(dir, baseline string) (report, error) {
	data, err := os.ReadFile(filepath.Join(dir, RunFile))
	if err != nil {
		return report{}, err
	}
	var r report
	if err := json.Unmarshal(data, &r.Run); err != nil {
		return report{}, fmt.Errorf("%s: %w", RunFile, err)
	}
	if baseline != "" {
		r.Run.Baseline = baseline
	}
	if !slices.ContainsFunc(r.Run.Engines, func(engine Engine) bool { return engine.Name == r.Run.Baseline }) {
		return report{}, fmt.Errorf("the run has no baseline engine %q", r.Run.Baseline)
	}
	samples, err := readSamples(filepath.Join(dir, SamplesFile))
	if err != nil {
		return report{}, err
	}
	samples, r.CompleteRounds = completeRounds(samples, r.Run.SamplesPerRound)
	if r.CompleteRounds == 0 {
		return report{}, errors.New("the run has no complete round")
	}
	type metricID struct{ mode, caseName, engine, metric string }
	index := make(map[metricID]int)
	for _, sample := range samples {
		for metric, value := range sample.Metrics {
			id := metricID{sample.Mode, sample.Case, sample.Engine, metric}
			i, ok := index[id]
			if !ok {
				i = len(r.Results)
				index[id] = i
				r.Results = append(r.Results, result{Mode: sample.Mode, Case: sample.Case, Engine: sample.Engine, Metric: metric})
			}
			r.Results[i].Samples = append(r.Results[i].Samples, value)
		}
	}
	for i := range r.Results {
		row := &r.Results[i]
		if len(row.Samples) != r.CompleteRounds {
			return report{}, fmt.Errorf("%s %s %s %s: found %d samples, expected %d", row.Mode, row.Case, row.Engine, row.Metric, len(row.Samples), r.CompleteRounds)
		}
		values := slices.Clone(row.Samples)
		slices.Sort(values)
		row.Min, row.Max = values[0], values[len(values)-1]
		row.Median = (values[(len(values)-1)/2] + values[len(values)/2]) / 2
		for _, value := range values {
			row.Mean += value
		}
		row.Mean /= float64(len(values))
	}
	slices.SortFunc(r.Results, func(a, b result) int {
		return cmp.Or(cmp.Compare(a.Mode, b.Mode), cmp.Compare(a.Case, b.Case), cmp.Compare(a.Engine, b.Engine), cmp.Compare(a.Metric, b.Metric))
	})
	baselines := make(map[caseID]result)
	for _, row := range r.Results {
		if row.Metric == "ns/op" && row.Engine == r.Run.Baseline {
			baselines[caseID{row.Mode, row.Case}] = row
		}
	}
	for _, other := range r.Results {
		base, ok := baselines[caseID{other.Mode, other.Case}]
		if !ok || other.Metric != "ns/op" || other.Engine == r.Run.Baseline || other.Median == 0 {
			continue
		}
		r.Comparisons = append(r.Comparisons, comparison{
			Mode: other.Mode, Case: other.Case, Peer: other.Engine,
			BaselineMedian: base.Median, PeerMedian: other.Median,
			BaselineMin: base.Min, BaselineMax: base.Max, PeerMin: other.Min, PeerMax: other.Max,
			SlowerByPct:   (base.Median/other.Median - 1) * 100,
			RangesOverlap: base.Min <= other.Max && other.Min <= base.Max,
		})
	}
	return r, nil
}
