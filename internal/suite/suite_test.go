package suite

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Issaminu/kvbench/benchmarks"
)

func TestDefinitionsAreValidAtEachScaleAndWorkload(t *testing.T) {
	for _, scale := range Scales {
		for _, workload := range Workloads {
			cases, err := Select(benchmarks.Files, scale, workload)
			if err != nil {
				t.Fatalf("%s %s: %v", scale, workload, err)
			}
			if len(cases) == 0 {
				t.Errorf("%s %s selects no cases", scale, workload)
			}
			for _, c := range cases {
				if strings.Contains(c.Name, "$") {
					t.Errorf("case name %q has a parameter without a value", c.Name)
				}
				if scale != "test" && c.Workload == "conformance" {
					t.Errorf("%s measures the conformance case %q", scale, c.Name)
				}
			}
		}
	}
}

func TestWorkloads(t *testing.T) {
	for workload, want := range map[string][]string{
		"reads": {"reads"}, "writes": {"writes", "deletes"}, "deletes": {"deletes"}, "mixed": {"mixed"},
	} {
		cases, err := Select(benchmarks.Files, "large", workload)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cases {
			if !slices.Contains(want, c.Workload) {
				t.Errorf("%s selects %q with workload %q", workload, c.Name, c.Workload)
			}
		}
	}
}

const testSizes = `{"records": {"test": 1, "light": 2, "medium": 3, "large": 4}}`

func selectTest(definition string) ([]Case, error) {
	files := fstest.MapFS{"sizes.json": {Data: []byte(testSizes)}, "group.json": {Data: []byte(definition)}}
	return Select(files, "medium", "all")
}

func TestMatrixAndSizes(t *testing.T) {
	cases, err := selectTest(`{"group": "g", "description": "d", "workload": "reads", "cases": [{
		"name": "v=${value}/${pair.name}",
		"matrix": {"value": [8, 16], "pair": [{"name": "a", "batch": 5}, {"name": "b", "batch": 6}]},
		"load": {"records": "${records}", "value": "${value}"},
		"steps": [{"op": "get-batch", "keys": 30, "batch": "${pair.batch}", "time": "main"}]
	}]}`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range cases {
		names = append(names, c.Name)
	}
	if want := []string{"g/v=8/a", "g/v=16/a", "g/v=8/b", "g/v=16/b"}; !slices.Equal(names, want) {
		t.Fatalf("names are %q, want %q", names, want)
	}
	if last := cases[3]; last.Load.Records != 3 || last.Load.Value != 16 || last.Steps[0].Batch != 6 || len(last.Modes) != 2 {
		t.Fatalf("case is %+v", last)
	}
}

func TestInvalidDefinitions(t *testing.T) {
	for name, definition := range map[string]string{
		"unknown field":     `{"group": "g", "description": "d", "cases": [{"name": "a", "steps": [{"op": "get", "cals": 1}]}]}`,
		"unknown parameter": `{"group": "g", "description": "d", "cases": [{"name": "a", "steps": [{"op": "get", "calls": "${missing}"}]}]}`,
		"unknown selection": `{"group": "g", "description": "d", "select": {"light": ["b"]}, "cases": [{"name": "a", "steps": []}]}`,
		"repeated name":     `{"group": "g", "description": "d", "cases": [{"name": "a", "steps": []}, {"name": "a", "steps": []}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := selectTest(definition); err == nil {
				t.Fatal("accepted an invalid definition")
			}
		})
	}
}

// With less cache, a case would measure the cache size of an engine and not its work.
func TestCacheHoldsEveryDataSetTwice(t *testing.T) {
	settings, err := ReadSettings(benchmarks.Files)
	if err != nil {
		t.Fatal(err)
	}
	cases, err := Select(benchmarks.Files, "large", "all")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if c.Load != nil && int(c.Load.Records)*int(c.Load.Value)*2 > settings.CacheBytes {
			t.Errorf("%s loads %d values of %d bytes, and the cache has %d bytes", c.Name, c.Load.Records, c.Load.Value, settings.CacheBytes)
		}
	}
}
