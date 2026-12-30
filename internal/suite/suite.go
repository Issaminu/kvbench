// Package suite reads the benchmark definitions in benchmarks/*.json and selects cases from them.
package suite

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Durability modes of a case.
const (
	Durable      = "durable"
	NoCommitSync = "no-commit-sync"
)

// Modes lists the durability modes in report order.
var Modes = []string{Durable, NoCommitSync}

// Scales lists the sizes that sizes.json defines. The test scale is for correctness and not for measurement.
var Scales = []string{"test", "light", "medium", "large"}

// Workloads lists the values that select cases for a run.
var Workloads = []string{"focused", "reads", "writes", "deletes", "mixed", "all"}

// Case is one benchmark at one scale, with every parameter replaced by its value.
type Case struct {
	Name        string   `json:"name"`
	Description string   `json:"description"` // Purpose of the case, for the reader of the file.
	Workload    string   `json:"workload"`
	Modes       []string `json:"modes"`
	Keys        Keys     `json:"keys"`
	Load        *Load    `json:"load"`
	Unit        string   `json:"unit"`
	Steps       []Step   `json:"steps"`
}

// Keys selects the key format of a case.
type Keys struct {
	Format string `json:"format"`
	Size   int    `json:"size"`
}

// Load writes the starting data in durable mode, and then reopens the database in the measured mode.
type Load struct {
	Records int `json:"records"`
	Value   int `json:"value"`
}

// Step is one part of a case. benchmarks/README.md defines each field.
type Step struct {
	Op           string `json:"op"`
	Mode         string `json:"mode"`
	Space        int    `json:"space"`
	Order        string `json:"order"`
	Records      int    `json:"records"`
	Skip         int    `json:"skip"`
	Calls        int    `json:"calls"`
	Keys         int    `json:"keys"`
	Batch        int    `json:"batch"`
	Value        int    `json:"value"`
	MissPercent  int    `json:"miss_percent"`
	Miss         string `json:"miss"`
	ReadPercent  int    `json:"read_percent"`
	Reads        int    `json:"reads"`
	Writes       int    `json:"writes"`
	Prefix       string `json:"prefix"`
	RangePercent *int   `json:"range_percent"`
	Limit        int    `json:"limit"`
	Reverse      bool   `json:"reverse"`
	Collections  int    `json:"collections"`
	Depth        int    `json:"depth"`
	Then         string `json:"then"`
	Clients      int    `json:"clients"`
	Latency      bool   `json:"latency"`
	Time         string `json:"time"`
	Label        string `json:"label"`
}

type file struct {
	Group       string              `json:"group"`
	Description string              `json:"description"`
	Workload    string              `json:"workload"`
	Modes       []string            `json:"modes"`
	Select      map[string][]string `json:"select"`
	Cases       []map[string]any    `json:"cases"`
}

// Select reads every benchmark file and returns the cases that scale and workload select.
// Each case name starts with the name of its group.
func Select(files fs.FS, scale, workload string) ([]Case, error) {
	if !slices.Contains(Scales, scale) {
		return nil, fmt.Errorf("unknown scale %q: use one of %s", scale, strings.Join(Scales, ", "))
	}
	if !slices.Contains(Workloads, workload) {
		return nil, fmt.Errorf("unknown workload %q: use one of %s", workload, strings.Join(Workloads, ", "))
	}
	var sizes map[string]map[string]int
	if err := readJSON(files, "sizes.json", &sizes); err != nil {
		return nil, err
	}
	parameters := make(map[string]any, len(sizes))
	for name, size := range sizes {
		value, ok := size[scale]
		if !ok || len(size) != len(Scales) {
			return nil, fmt.Errorf("sizes.json: %s must have one value for each scale", name)
		}
		parameters[name] = value
	}
	names, err := fs.Glob(files, "*.json")
	if err != nil {
		return nil, err
	}
	var selected []Case
	for _, name := range names {
		if base := path.Base(name); base == "sizes.json" || base == "settings.json" {
			continue
		}
		cases, err := selectFromFile(files, name, scale, workload, parameters)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		selected = append(selected, cases...)
	}
	return selected, nil
}

func selectFromFile(files fs.FS, name, scale, workload string, sizes map[string]any) ([]Case, error) {
	var group file
	if err := readJSON(files, name, &group); err != nil {
		return nil, err
	}
	if group.Group == "" || group.Description == "" {
		return nil, fmt.Errorf("group and description are required")
	}
	var cases []Case
	known := make(map[string]bool)
	for _, template := range group.Cases {
		expanded, err := expand(template, sizes)
		if err != nil {
			return nil, err
		}
		for _, c := range expanded {
			if known[c.Name] {
				return nil, fmt.Errorf("case %q has two definitions", c.Name)
			}
			known[c.Name] = true
			if c.Workload == "" {
				c.Workload = group.Workload
			}
			if c.Modes == nil {
				c.Modes = group.Modes
			}
			if c.Modes == nil {
				c.Modes = Modes
			}
			cases = append(cases, c)
		}
	}
	for selection, names := range group.Select {
		if selection != "focused" && !slices.Contains(Scales, selection) {
			return nil, fmt.Errorf("select has unknown scale %q", selection)
		}
		for _, name := range names {
			if !known[name] {
				return nil, fmt.Errorf("select %s names unknown case %q", selection, name)
			}
		}
	}
	cases = slices.DeleteFunc(cases, func(c Case) bool {
		if workload == "focused" {
			return !slices.Contains(group.Select["focused"], c.Name)
		}
		if names, ok := group.Select[scale]; ok && !slices.Contains(names, c.Name) {
			return true
		}
		return !workloadSelects(workload, c.Workload)
	})
	for i := range cases {
		cases[i].Name = group.Group + "/" + cases[i].Name
	}
	return cases, nil
}

func workloadSelects(workload, caseWorkload string) bool {
	return workload == "all" || workload == caseWorkload || workload == "writes" && caseWorkload == "deletes"
}

func readJSON(files fs.FS, name string, target any) error {
	data, err := fs.ReadFile(files, name)
	if err != nil {
		return err
	}
	return decodeStrict(data, target)
}

// decodeStrict rejects unknown fields, so a spelling mistake in a definition cannot change a benchmark silently.
func decodeStrict(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

// expand returns one case for each combination of the matrix values of template.
func expand(template map[string]any, sizes map[string]any) ([]Case, error) {
	matrix, _ := template["matrix"].(map[string]any)
	combinations := []map[string]any{sizes}
	for _, name := range slices.Sorted(maps.Keys(matrix)) {
		values, ok := matrix[name].([]any)
		if !ok || len(values) == 0 {
			return nil, fmt.Errorf("matrix %q must be a list of values", name)
		}
		if _, ok := sizes[name]; ok {
			return nil, fmt.Errorf("matrix %q has the name of a size", name)
		}
		var next []map[string]any
		for _, combination := range combinations {
			for _, value := range values {
				parameters := maps.Clone(combination)
				parameters[name] = value
				if fields, ok := value.(map[string]any); ok {
					for field, value := range fields {
						parameters[name+"."+field] = value
					}
				}
				next = append(next, parameters)
			}
		}
		combinations = next
	}
	body := maps.Clone(template)
	delete(body, "matrix")
	cases := make([]Case, 0, len(combinations))
	for _, parameters := range combinations {
		replaced, err := substitute(body, parameters)
		if err != nil {
			return nil, fmt.Errorf("case %v: %w", template["name"], err)
		}
		data, err := json.Marshal(replaced)
		if err != nil {
			return nil, err
		}
		var c Case
		if err := decodeStrict(data, &c); err != nil {
			return nil, fmt.Errorf("case %v: %w", template["name"], err)
		}
		cases = append(cases, c)
	}
	return cases, nil
}

var parameterPattern = regexp.MustCompile(`\$\{([a-z_.]+)\}`)

// substitute replaces each ${name} in node.
// A string that is only one parameter takes the type of the parameter value.
func substitute(node any, parameters map[string]any) (any, error) {
	switch node := node.(type) {
	case map[string]any:
		result := make(map[string]any, len(node))
		for name, child := range node {
			replaced, err := substitute(child, parameters)
			if err != nil {
				return nil, err
			}
			result[name] = replaced
		}
		return result, nil
	case []any:
		result := make([]any, len(node))
		for i, child := range node {
			replaced, err := substitute(child, parameters)
			if err != nil {
				return nil, err
			}
			result[i] = replaced
		}
		return result, nil
	case string:
		var unknown string
		lookup := func(match string) any {
			name := match[2 : len(match)-1]
			value, ok := parameters[name]
			if !ok {
				unknown = name
			}
			return value
		}
		var result any
		if match := parameterPattern.FindString(node); match != "" && match == node {
			result = lookup(match)
		} else {
			result = parameterPattern.ReplaceAllStringFunc(node, func(match string) string { return fmt.Sprint(lookup(match)) })
		}
		if unknown != "" {
			return nil, fmt.Errorf("unknown parameter %q", unknown)
		}
		return result, nil
	default:
		return node, nil
	}
}
