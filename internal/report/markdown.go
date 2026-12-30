package report

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// notSupportedCell is the value of a case that an engine does not support.
const notSupportedCell = "—"

// writeEngines names the version and the language of each engine, because a language binding can add time to each call.
func writeEngines(b *strings.Builder, run Run) {
	if len(run.Engines) == 0 {
		return
	}
	b.WriteString("| Engine | Version | Driver |\n| --- | --- | --- |\n")
	for _, engine := range run.Engines {
		fmt.Fprintf(b, "| %s | %s | %s (%s) |\n", engine.Name, engine.Version, engine.Driver, engine.Runtime)
	}
	fmt.Fprintf(b, "\nEvery engine: pages of %d bytes, %s of cache, and %s of log.\n\n", run.Settings.PageBytes, formatMiB(float64(run.Settings.CacheBytes)), formatMiB(float64(run.Settings.LogBytes)))
}

func formatNS(ns float64) string {
	switch {
	case ns >= 1e9:
		return fmt.Sprintf("%.2fs", ns/1e9)
	case ns >= 1e6:
		return fmt.Sprintf("%.2fms", ns/1e6)
	case ns >= 1e3:
		return fmt.Sprintf("%.2fµs", ns/1e3)
	default:
		return fmt.Sprintf("%.1fns", ns)
	}
}

func formatMiB(bytes float64) string { return fmt.Sprintf("%.1f MiB", bytes/(1<<20)) }

func formatRange(median, minValue, maxValue float64) string {
	return fmt.Sprintf("%s (%s–%s)", formatNS(median), formatNS(minValue), formatNS(maxValue))
}

func writeGaps(b *strings.Builder, baseline, peer, label string, rows []comparison) {
	if len(rows) == 0 {
		return
	}
	slices.SortFunc(rows, func(a, c comparison) int {
		if label == "Slower" {
			return cmp.Compare(c.SlowerByPct, a.SlowerByPct)
		}
		return cmp.Compare(a.SlowerByPct, c.SlowerByPct)
	})
	fmt.Fprintf(b, "**Largest clear gaps: %s %s**\n\n| Case | Median gap | %s median (range) | %s median (range) |\n| --- | ---: | ---: | ---: |\n", baseline, strings.ToLower(label), baseline, peer)
	for _, row := range rows[:min(5, len(rows))] {
		gap := row.SlowerByPct
		if label == "Faster" {
			gap = -gap
		}
		gapText := fmt.Sprintf("%.1f%% %s", gap, strings.ToLower(label))
		if gap >= 90 && label == "Faster" && row.BaselineMedian > 0 {
			gapText = fmt.Sprintf("%.1f× faster", row.PeerMedian/row.BaselineMedian)
		} else if gap >= 100 && label == "Slower" {
			gapText = fmt.Sprintf("%.1f× slower", row.BaselineMedian/row.PeerMedian)
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s |\n", row.Case, gapText, formatRange(row.BaselineMedian, row.BaselineMin, row.BaselineMax), formatRange(row.PeerMedian, row.PeerMin, row.PeerMax))
	}
	b.WriteByte('\n')
}

// orderedEngines returns the engines of the run, with the baseline first and the others in alphabetical order.
func orderedEngines(run Run) []string {
	var engines []string
	for _, engine := range run.Engines {
		if engine.Name != run.Baseline {
			engines = append(engines, engine.Name)
		}
	}
	slices.Sort(engines)
	return append([]string{run.Baseline}, engines...)
}

type caseID struct{ mode, name string }

// notSupported returns the reason for each engine that does not support a case.
func notSupported(run Run) map[caseID]map[string]string {
	reasons := make(map[caseID]map[string]string)
	for _, skip := range run.Skipped {
		id := caseID{skip.Mode, skip.Case}
		if reasons[id] == nil {
			reasons[id] = make(map[string]string)
		}
		reasons[id][skip.Engine] = skip.Reason
	}
	return reasons
}

// writeMatrix writes the median of one metric for each case of a mode and each engine.
// An engine that does not support a case has a dash. A case that no engine supports has only dashes.
func writeMatrix(b *strings.Builder, run Run, mode string, rows []result, format func(float64) string) {
	engines := orderedEngines(run)
	if len(engines) < 2 || len(rows) == 0 {
		return
	}
	byCase := make(map[string]map[string]float64)
	for _, row := range rows {
		if byCase[row.Case] == nil {
			byCase[row.Case] = make(map[string]float64)
		}
		byCase[row.Case][row.Engine] = row.Median
	}
	skipped := notSupported(run)
	for id, reasons := range skipped {
		if id.mode == mode && len(reasons) == len(engines) {
			byCase[id.name] = nil
		}
	}
	fmt.Fprintf(b, "| Case | %s |\n| --- |%s\n", strings.Join(engines, " | "), strings.Repeat(" ---: |", len(engines)))
	for _, name := range slices.Sorted(maps.Keys(byCase)) {
		fmt.Fprintf(b, "| %s |", name)
		for _, engine := range engines {
			cell := ""
			if median, ok := byCase[name][engine]; ok {
				cell = format(median)
			} else if _, ok := skipped[caseID{mode, name}][engine]; ok {
				cell = notSupportedCell
			}
			fmt.Fprintf(b, " %s |", cell)
		}
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
}

// writeNotSupported tells why an engine has dashes.
func writeNotSupported(b *strings.Builder, run Run) {
	if len(run.Skipped) == 0 {
		return
	}
	type group struct{ engine, reason string }
	counts := make(map[group]int)
	for _, skip := range run.Skipped {
		counts[group{skip.Engine, skip.Reason}]++
	}
	b.WriteString("## Not supported\n\nA dash (—) in a table shows that the engine does not support the case. KVBench does not imitate a missing operation.\n\n| Engine | Reason | Cases |\n| --- | --- | ---: |\n")
	for _, key := range slices.SortedFunc(maps.Keys(counts), func(a, c group) int {
		return cmp.Or(cmp.Compare(a.engine, c.engine), cmp.Compare(a.reason, c.reason))
	}) {
		fmt.Fprintf(b, "| %s | %s | %d |\n", key.engine, key.reason, counts[key])
	}
	b.WriteByte('\n')
}

func markdown(r report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# KVBench report\n\n%d measured samples per case.\n\n", r.CompleteRounds)
	if r.CompleteRounds < r.Run.Rounds {
		fmt.Fprintf(&b, "**The run stopped after %d of %d rounds.**\n\n", r.CompleteRounds, r.Run.Rounds)
	}
	writeEngines(&b, r.Run)
	b.WriteString("Matched engine gaps use median time. Clear gaps have nonoverlapping observed ranges. This is a useful lead, not proof of a stable speed difference. [results.csv](results.csv) has every metric of every case. [summary.csv](summary.csv), [comparisons.csv](comparisons.csv), and `report.json` have the ranges.\n\n")
	writeNotSupported(&b, r.Run)
	for _, mode := range []string{"durable", "no-commit-sync"} {
		var timings, memory []result
		for _, row := range r.Results {
			if row.Mode == mode && row.Metric == PeakMemoryMetric {
				memory = append(memory, row)
			}
			if row.Mode == mode && row.Metric == "ns/op" {
				timings = append(timings, row)
			}
		}
		if len(timings) == 0 {
			continue
		}
		caseWord := "cases"
		if len(timings) == 1 {
			caseWord = "case"
		}
		fmt.Fprintf(&b, "## %s\n\n%d timed %s.\n\n", mode, len(timings), caseWord)
		if len(r.Run.Engines) >= 2 {
			writeMatrix(&b, r.Run, mode, timings, formatNS)
		} else if len(timings) <= 10 && len(r.Comparisons) == 0 {
			b.WriteString("| Case | Median (range) |\n| --- | ---: |\n")
			for _, row := range timings {
				fmt.Fprintf(&b, "| %s | %s |\n", row.Case, formatRange(row.Median, row.Min, row.Max))
			}
			b.WriteByte('\n')
		}
		peerSet := make(map[string]struct{})
		for _, row := range r.Comparisons {
			if row.Mode == mode {
				peerSet[row.Peer] = struct{}{}
			}
		}
		var peers []string
		for peer := range peerSet {
			peers = append(peers, peer)
		}
		slices.Sort(peers)
		for _, peer := range peers {
			var faster, slower []comparison
			matched, overlapping := 0, 0
			for _, row := range r.Comparisons {
				if row.Mode != mode || row.Peer != peer {
					continue
				}
				matched++
				if row.RangesOverlap || row.SlowerByPct == 0 {
					overlapping++
				} else if row.SlowerByPct > 0 {
					slower = append(slower, row)
				} else {
					faster = append(faster, row)
				}
			}
			if matched == 0 {
				continue
			}
			fmt.Fprintf(&b, "### %s against %s\n\n%d matched cases: %d clear faster, %d clear slower, %d with overlapping ranges or equal medians.\n\n", r.Run.Baseline, peer, matched, len(faster), len(slower), overlapping)
			writeGaps(&b, r.Run.Baseline, peer, "Slower", slower)
			writeGaps(&b, r.Run.Baseline, peer, "Faster", faster)
		}
		if len(memory) > 0 && len(r.Run.Engines) >= 2 {
			b.WriteString("### Peak process memory\n\nMedian of the largest resident memory. It includes the load, the plan of the case, the language runtime, and the resident pages of mapped files.\n\n")
			writeMatrix(&b, r.Run, mode, memory, formatMiB)
		}
	}
	writeProfileLeads(&b, r)
	return b.String()
}
