package report

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ProfileSummaryFile is the summary that a driver writes to the directory of each profiled case.
const ProfileSummaryFile = "summary.json"

const indexFile = "index.json"

// ProfileEntry is one profiled case.
type ProfileEntry struct {
	ID      string `json:"id"`
	Mode    string `json:"mode"`
	Case    string `json:"case"`
	Engine  string `json:"engine"`
	Repeats int    `json:"repeats"`
}

// profileSummary is the summary.json file that docs/driver-protocol.md defines.
type profileSummary struct {
	CPUMilliseconds float64       `json:"cpu_ms"`
	CPUSelf         []hotFunction `json:"cpu_self"`
	CPUTotal        []hotFunction `json:"cpu_total"`
	AllocSelf       []hotFunction `json:"alloc_self,omitempty"`
	AllocTotal      []hotFunction `json:"alloc_total,omitempty"`
}

type hotFunction struct {
	Function string `json:"function"`
	PerRun   string `json:"per_run"`
	Percent  string `json:"percent"`
}

type caseProfile struct {
	ProfileEntry
	MedianNSPerOp float64        `json:"median_ns_per_op"`
	PeerGaps      []peerGap      `json:"peer_gaps,omitempty"`
	SparseCPU     bool           `json:"sparse_cpu"`  // Too few samples for a list of functions.
	LimitedCPU    bool           `json:"limited_cpu"` // Enough samples for the first functions only.
	Summary       profileSummary `json:"summary"`
}

type peerGap struct {
	Peer          string  `json:"peer"`
	SlowerByPct   float64 `json:"baseline_slower_by_percent"`
	RangesOverlap bool    `json:"ranges_overlap"`
}

// WriteProfileIndex records which case each profile directory belongs to.
func WriteProfileIndex(dir string, entries []ProfileEntry) error {
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ProfileDir, indexFile), append(data, '\n'), 0644)
}

func readProfiles(dir string, r report) ([]caseProfile, error) {
	index, err := os.ReadFile(filepath.Join(dir, ProfileDir, indexFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []ProfileEntry
	if err := json.Unmarshal(index, &entries); err != nil {
		return nil, fmt.Errorf("profile index: %w", err)
	}
	var profiles []caseProfile
	for _, entry := range entries {
		position := slices.IndexFunc(r.Results, func(row result) bool {
			return row.Metric == "ns/op" && row.Mode == entry.Mode && row.Case == entry.Case && row.Engine == entry.Engine
		})
		if position < 0 || entry.Repeats < 1 {
			return nil, fmt.Errorf("profile %s has no matching result", entry.ID)
		}
		p := caseProfile{ProfileEntry: entry, MedianNSPerOp: r.Results[position].Median}
		if p.Engine == r.Run.Baseline {
			for _, comparison := range r.Comparisons {
				if comparison.Mode == p.Mode && comparison.Case == p.Case {
					p.PeerGaps = append(p.PeerGaps, peerGap{Peer: comparison.Peer, SlowerByPct: comparison.SlowerByPct, RangesOverlap: comparison.RangesOverlap})
				}
			}
		}
		data, err := os.ReadFile(filepath.Join(dir, ProfileDir, p.ID, ProfileSummaryFile))
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &p.Summary); err != nil {
			return nil, fmt.Errorf("profile %s: %w", p.ID, err)
		}
		p.SparseCPU = p.Summary.CPUMilliseconds < 200
		p.LimitedCPU = !p.SparseCPU && p.Summary.CPUMilliseconds < 1000
		profiles = append(profiles, p)
	}
	return profiles, nil
}

// writeProfileLeads lists the profiles of the baseline that can explain a clear slower gap.
func writeProfileLeads(b *strings.Builder, r report) {
	if len(r.Profiles) == 0 {
		return
	}
	var leads []caseProfile
	sparse, limited := 0, 0
	for _, p := range r.Profiles {
		if p.Engine != r.Run.Baseline {
			continue
		}
		if p.SparseCPU {
			sparse++
			continue
		}
		if p.LimitedCPU {
			limited++
		}
		for _, gap := range p.PeerGaps {
			if gap.SlowerByPct > 0 && !gap.RangesOverlap {
				leads = append(leads, p)
				break
			}
		}
	}
	slices.SortFunc(leads, func(a, c caseProfile) int {
		return cmp.Compare(c.Summary.CPUMilliseconds, a.Summary.CPUMilliseconds)
	})
	fmt.Fprintf(b, "## Profile leads\n\n%d profiles of %s have less than 200 ms of CPU samples, and %d more have less than 1 s. These need more runs for an exact list of functions. The table shows up to five cases with a clear slower gap and at least 200 ms of CPU samples. The CPU total covers all runs. The values of a function are for one run. An inclusive value contains the called functions.\n\n", sparse, r.Run.Baseline, limited)
	if len(leads) > 0 {
		b.WriteString("| Case | Peer gap | Total CPU samples | CPU self per run | CPU inclusive per run | Allocation inclusive per run | Files |\n| --- | --- | ---: | --- | --- | --- | --- |\n")
	}
	for _, p := range leads[:min(5, len(leads))] {
		var gaps []string
		for _, gap := range p.PeerGaps {
			if gap.SlowerByPct > 0 && !gap.RangesOverlap {
				gaps = append(gaps, fmt.Sprintf("+%.1f%% vs %s", gap.SlowerByPct, gap.Peer))
			}
		}
		cpuTime := fmt.Sprintf("%.0fms", p.Summary.CPUMilliseconds)
		cpuSelf, cpuTotal := firstFunction(p.Summary.CPUSelf), firstFunction(p.Summary.CPUTotal)
		if p.LimitedCPU {
			cpuTime += " (limited)"
		}
		fmt.Fprintf(b, "| %s: %s | %s | %s | %s | %s | %s | [profiles](profiles/%s) |\n", p.Mode, p.Case, strings.Join(gaps, "<br>"), cpuTime, cpuSelf, cpuTotal, firstFunction(p.Summary.AllocTotal), p.ID)
	}
	b.WriteString("\nThe [profile index](profiles/index.json) gives the case of each profile directory. Each directory has a `summary.json` file with more functions.\n\n")
}

func firstFunction(functions []hotFunction) string {
	if len(functions) == 0 {
		return "—"
	}
	return functions[0].Function + " (" + functions[0].PerRun + ", " + functions[0].Percent + ")"
}
