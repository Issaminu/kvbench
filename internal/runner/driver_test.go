package runner

import (
	"slices"
	"testing"

	"github.com/Issaminu/kvbench/internal/plan"
)

func TestDriverMustDeclareMissingOperations(t *testing.T) {
	all := plan.OpNames()
	withoutTransaction := slices.DeleteFunc(plan.OpNames(), func(name string) bool { return name == "transaction" })
	for _, test := range []struct {
		name         string
		operations   []string
		notSupported []string
		valid        bool
	}{
		{"all operations", all, nil, true},
		{"declared", withoutTransaction, []string{"transaction"}, true},
		{"lost by mistake", withoutTransaction, nil, false},
		{"declared but present", all, []string{"transaction"}, false},
		{"unknown name", append(slices.Clone(all), "tranaction"), nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := checkOperations(&Engine{Name: "engine", Operations: test.operations}, test.notSupported)
			if (err == nil) != test.valid {
				t.Errorf("error is %v", err)
			}
		})
	}
}
