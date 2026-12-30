package plan

import (
	"bytes"
	"encoding/binary"
	"hash/fnv"
	"slices"
	"testing"

	"github.com/Issaminu/kvbench/benchmarks"
	"github.com/Issaminu/kvbench/internal/suite"
)

func compileOne(t *testing.T, c suite.Case) *Plan {
	t.Helper()
	c.Name = "test"
	plans, err := Compile(c, suite.Durable)
	if err != nil {
		t.Fatal(err)
	}
	return plans[len(plans)-1]
}

// mainOps returns the calls of the first step with a timer.
func mainOps(p *Plan) (Step, []Op) {
	index := slices.IndexFunc(p.Steps, func(step Step) bool { return step.Flags&StepTimed != 0 })
	step := p.Steps[index]
	return step, p.Ops[step.First : step.First+step.Count]
}

func (p *Plan) testKey(index uint32) string {
	item := p.Items[index]
	return string(p.Blob[item.KeyOffset : item.KeyOffset+uint64(item.KeyLength)])
}

// TestAllCasesCompile also runs the checks in the compiler: each write changes its key, and two clients never change one key.
func TestAllCasesCompile(t *testing.T) {
	for _, scale := range suite.Scales {
		cases, err := suite.Select(benchmarks.Files, scale, "all")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cases {
			for _, mode := range c.Modes {
				if _, err := Compile(c, mode); err != nil {
					t.Errorf("%s: %v", scale, err)
				}
			}
		}
	}
}

// TestPlanBytesAreStable fails when a change alters the work of existing cases.
// Results from before and after such a change are not comparable. Update the hash only for an intended change.
func TestPlanBytesAreStable(t *testing.T) {
	cases, err := suite.Select(benchmarks.Files, "test", "all")
	if err != nil {
		t.Fatal(err)
	}
	hash := fnv.New64a()
	for _, c := range cases {
		// Conformance cases have no measurements.
		if c.Workload == "conformance" {
			continue
		}
		for _, mode := range c.Modes {
			plans, err := Compile(c, mode)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range plans {
				data, err := p.Encode()
				if err != nil {
					t.Fatal(err)
				}
				hash.Write(data)
			}
		}
	}
	if got, want := hash.Sum64(), uint64(0x286998108eb2541c); got != want {
		t.Fatalf("plan hash is %#x, want %#x", got, want)
	}
}

func TestEncodeLayout(t *testing.T) {
	p := &Plan{
		Steps: []Step{{Kind: StepRun, Count: 1, Entries: 5}},
		Ops:   []Op{{Kind: OpGet, ReadItems: 1}},
		Items: []Item{{KeyOffset: 1, KeyLength: 2, ValueLength: NoValue}},
		Blob:  []byte("abc"),
	}
	data, err := p.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var header [8]uint64
	if err := binary.Read(bytes.NewReader(data[8:]), binary.LittleEndian, &header); err != nil {
		t.Fatal(err)
	}
	if want := [8]uint64{72, 1, 112, 1, 144, 1, 168, 3}; string(data[:8]) != Magic || header != want || string(data[168:]) != "abc" {
		t.Fatalf("header is %v, want %v; file has %d bytes", header, want, len(data))
	}
}

func TestMissingKeysHaveTheNamedPosition(t *testing.T) {
	comp := &compiler{}
	first, middle, next, last := comp.makeKey(1, 0), comp.makeKey(1, 50), comp.makeKey(1, 51), comp.makeKey(1, 99)
	below, _ := comp.missingKey("below", 0)
	between, _ := comp.missingKey("between", 50)
	above, _ := comp.missingKey("above", 0)
	if below >= first || between <= middle || between >= next || above <= last {
		t.Fatalf("missing keys are %x, %x, and %x", below, between, above)
	}
}

func TestOrders(t *testing.T) {
	comp := &compiler{permutations: make(map[[2]int][]int)}
	for _, order := range []string{"sequential", "random", "shuffled"} {
		indexes, err := comp.indexes(suite.Step{Order: order}, 1_000, 1_000, 100)
		if err != nil {
			t.Fatal(err)
		}
		sorted := slices.Clone(indexes)
		slices.Sort(sorted)
		if len(slices.Compact(sorted)) != 1_000 {
			t.Errorf("%s does not use each record one time", order)
		}
		if (order == "sequential") != slices.IsSorted(indexes) {
			t.Errorf("%s has the wrong order", order)
		}
	}
	hot, err := comp.indexes(suite.Step{Order: "hot"}, 10_000, 100_000, 1)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, index := range hot {
		if index < 2_000 {
			count++
		}
	}
	if count != 80_000 {
		t.Errorf("hot reads are %d, want 80000", count)
	}
}

func TestMixedClientsWriteTheirOwnKeys(t *testing.T) {
	const clients = 8
	p := compileOne(t, suite.Case{
		Load:  &suite.Load{Records: 1_003, Value: 16},
		Steps: []suite.Step{{Op: "mixed", Order: "uniform", ReadPercent: 50, Calls: 5_000, Value: 16, Clients: clients, Time: "main"}},
	})
	step, ops := mainOps(p)
	writes := 0
	for index, op := range ops {
		if op.Kind != OpPut {
			continue
		}
		writes++
		key := p.testKey(op.FirstItem)
		client := (index*clients + clients - 1) / len(ops)
		for index < len(ops)*client/clients {
			client--
		}
		if got := int(binary.BigEndian.Uint64([]byte(key[8:])) % clients); got != client {
			t.Fatalf("call %d of client %d writes a key of client %d", index, client, got)
		}
	}
	if writes != 2_500 {
		t.Errorf("writes are %d, want 2500", writes)
	}
	if step.Flags&StepChecksum != 0 || step.Entries != 2_500 {
		t.Errorf("step is %+v, want 2500 entries and no checksum", step)
	}
}

func TestCompileRejectsUnsafeCases(t *testing.T) {
	load := &suite.Load{Records: 10, Value: 16}
	for name, c := range map[string]suite.Case{
		"two clients change one key": {Load: load, Steps: []suite.Step{{Op: "put", Calls: 20, Value: 16, Clients: 2, Time: "main"}}},
		"no main timer":              {Load: load, Steps: []suite.Step{{Op: "get", Calls: 1}}},
		"closed at the end":          {Load: load, Steps: []suite.Step{{Op: "close", Time: "main"}}},
		"calls after close":          {Load: load, Steps: []suite.Step{{Op: "close"}, {Op: "get", Calls: 1, Time: "main"}}},
		"no batch":                   {Load: load, Steps: []suite.Step{{Op: "get-batch", Keys: 10, Time: "main"}}},
	} {
		if _, err := Compile(c, suite.Durable); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLastWriteOfARepeatedKeyWins(t *testing.T) {
	p := compileOne(t, suite.Case{
		Load:  &suite.Load{Records: 64, Value: 16},
		Steps: []suite.Step{{Op: "put-batch", Order: "repeat", Keys: 32, Batch: 32, Value: 16, Time: "main"}},
	})
	_, ops := mainOps(p)
	last := make(map[string]Item)
	for i := range ops[0].WriteItems {
		index := ops[0].FirstItem + i
		last[p.testKey(index)] = p.Items[index]
	}
	if len(last) != repeatedKeys {
		t.Fatalf("the batch has %d different keys, want %d", len(last), repeatedKeys)
	}
	verify := p.Steps[len(p.Steps)-1]
	for i := range verify.Count {
		index := verify.First + i
		if want, ok := last[p.testKey(index)]; ok && p.Items[index].ValueOffset != want.ValueOffset {
			t.Fatalf("the expected value of key %x is not its last write", p.testKey(index))
		}
	}
}

func TestCrashStartsANewPlan(t *testing.T) {
	c := suite.Case{Name: "test", Steps: []suite.Step{{Op: "open"}, {Op: "put", Records: 1, Calls: 1, Value: 8}, {Op: "crash"}, {Op: "open", Time: "main"}}}
	plans, err := Compile(c, suite.Durable)
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 2 || !plans[0].Crashes || plans[1].Crashes {
		t.Fatalf("got %d plans", len(plans))
	}
	if last := plans[1].Steps[len(plans[1].Steps)-1]; last.Kind != StepVerify || last.Count != 1 {
		t.Fatalf("the second plan does not check the acknowledged write: %+v", last)
	}
}

// Badger rejects a transaction with much more than 1 MiB of keys.
func TestLoadLimitsTheKeyBytesOfABatch(t *testing.T) {
	for size, want := range map[int]int{16: 1000, 32768: 32} {
		p := compileOne(t, suite.Case{
			Keys:  suite.Keys{Format: "binary", Size: size},
			Load:  &suite.Load{Records: 2000, Value: 1},
			Steps: []suite.Step{{Op: "get", Order: "random", Calls: 1, Time: "main"}},
		})
		load := p.Steps[1]
		if got := int(p.Ops[load.First].WriteItems); got != want {
			t.Errorf("a load with keys of %d bytes has %d keys in a batch, want %d", size, got, want)
		}
	}
}
