package main

import (
	"slices"
	"testing"
)

const testTop = `Duration: 1s, Total samples = 100ms (10%)
      flat  flat%   sum%        cum   cum%
      60ms 60.00% 60.00%       60ms 60.00%  runtime.mallocgc
      20ms 20.00% 80.00%       30ms 30.00%  github.com/Issaminu/kvlite.(*DB).Get
      10ms 10.00% 90.00%       10ms 10.00%  go.etcd.io/bbolt.(*DB).View (inline)
       5ms  5.00% 95.00%        5ms  5.00%  go.etcd.io/bbolt/internal/common.(*Page).Meta
`

func TestReadTop(t *testing.T) {
	for _, test := range []struct {
		name       string
		prefixes   [][2]string
		cumulative bool
		want       []hotFunction
	}{
		{"kvlite", functionPrefixes[EngineKVLite], true, []hotFunction{{"kvlite.(*DB).Get", "30ms", "30.00%"}}},
		{"bbolt", functionPrefixes[EngineBBolt], false, []hotFunction{{"bbolt.(*DB).View (inline)", "10ms", "10.00%"}, {"bbolt/internal/common.(*Page).Meta", "5ms", "5.00%"}}},
	} {
		if got := readTop(testTop, test.cumulative, test.prefixes); !slices.Equal(got, test.want) {
			t.Errorf("%s: functions are %v, want %v", test.name, got, test.want)
		}
	}
	if got := readTop(testTop, false, nil); len(got) != hotFunctions || got[0].Function != "runtime.mallocgc" {
		t.Errorf("functions of all packages are %v", got)
	}
	if got, err := sampledCPU(testTop, 5); err != nil || got != 500 {
		t.Errorf("sampled CPU is %v with error %v, want 500", got, err)
	}
	if _, err := sampledCPU("", 5); err == nil {
		t.Error("accepted a profile without a total time")
	}
}
