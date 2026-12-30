// Package report summarizes the samples of one benchmark run.
package report

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

// Files of a results directory.
const (
	RunFile     = "run.json"
	SamplesFile = "samples.jsonl"
	ProfileDir  = "profiles"
)

func writeCSV(path string, header []string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	err = w.Write(header)
	if err == nil {
		err = w.WriteAll(rows)
	}
	return errors.Join(err, f.Close())
}

func number(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }

// resultMatrix returns the median of every metric of every case, with one column for each engine.
// A dash shows a case that the engine does not support. An empty value shows a metric that the engine does not have.
func resultMatrix(r report) (header []string, rows [][]string) {
	engines := orderedEngines(r.Run)
	skipped := notSupported(r.Run)
	type rowID struct {
		caseID
		metric string
	}
	medians := make(map[rowID]map[string]string)
	add := func(id rowID) {
		if medians[id] == nil {
			medians[id] = maps.Clone(skipped[id.caseID])
			for engine := range medians[id] {
				medians[id][engine] = notSupportedCell
			}
			if medians[id] == nil {
				medians[id] = make(map[string]string)
			}
		}
	}
	for _, row := range r.Results {
		id := rowID{caseID{row.Mode, row.Case}, row.Metric}
		add(id)
		medians[id][row.Engine] = number(row.Median)
	}
	for id, reasons := range skipped {
		if len(reasons) == len(engines) {
			add(rowID{id, "ns/op"})
		}
	}
	for _, id := range slices.SortedFunc(maps.Keys(medians), func(a, b rowID) int {
		return cmp.Or(cmp.Compare(a.mode, b.mode), cmp.Compare(a.name, b.name), cmp.Compare(a.metric, b.metric))
	}) {
		row := []string{id.mode, id.name, id.metric}
		for _, engine := range engines {
			row = append(row, medians[id][engine])
		}
		rows = append(rows, row)
	}
	return append([]string{"mode", "case", "metric"}, engines...), rows
}

// Write computes the summary of the results in dir, writes the report files, and prints the report to output.
// An empty baseline selects the baseline of the run.
func Write(dir, baseline string, output io.Writer) error {
	r, err := collect(dir, baseline)
	if err != nil {
		return err
	}
	r.Profiles, err = readProfiles(dir, r)
	if err != nil {
		return err
	}
	if r.Comparisons == nil {
		r.Comparisons = []comparison{}
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), append(data, '\n'), 0644); err != nil {
		return err
	}
	var summary, metrics, comparisons [][]string
	for _, row := range r.Results {
		metrics = append(metrics, []string{row.Mode, row.Case, row.Engine, row.Metric, strconv.Itoa(len(row.Samples)), number(row.Mean), number(row.Median), number(row.Min), number(row.Max)})
		if row.Metric == "ns/op" {
			summary = append(summary, []string{row.Mode, row.Case, row.Engine, strconv.Itoa(len(row.Samples)), number(row.Mean), number(row.Median), number(row.Min), number(row.Max)})
		}
	}
	for _, row := range r.Comparisons {
		comparisons = append(comparisons, []string{row.Mode, row.Case, row.Peer, number(row.BaselineMedian), number(row.PeerMedian), number(row.BaselineMin), number(row.BaselineMax), number(row.PeerMin), number(row.PeerMax), number(row.SlowerByPct), strconv.FormatBool(row.RangesOverlap)})
	}
	if err := writeCSV(filepath.Join(dir, "summary.csv"), []string{"mode", "case", "engine", "samples", "mean_ns_per_op", "median_ns_per_op", "min_ns_per_op", "max_ns_per_op"}, summary); err != nil {
		return err
	}
	if err := writeCSV(filepath.Join(dir, "metrics.csv"), []string{"mode", "case", "engine", "metric", "samples", "mean", "median", "min", "max"}, metrics); err != nil {
		return err
	}
	if err := writeCSV(filepath.Join(dir, "comparisons.csv"), []string{"mode", "case", "peer", "baseline_median_ns_per_op", "peer_median_ns_per_op", "baseline_min_ns_per_op", "baseline_max_ns_per_op", "peer_min_ns_per_op", "peer_max_ns_per_op", "baseline_slower_by_percent", "ranges_overlap"}, comparisons); err != nil {
		return err
	}
	header, rows := resultMatrix(r)
	if err := writeCSV(filepath.Join(dir, "results.csv"), header, rows); err != nil {
		return err
	}
	text := markdown(r)
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(text), 0644); err != nil {
		return err
	}
	_, err = io.WriteString(output, text)
	return err
}
