package plan

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/Issaminu/kvbench/internal/suite"
)

const (
	loadBatchKeys     = 1_000
	loadBatchKeyBytes = 1 << 20 // Badger limits the bytes of a transaction.
	minimumPoolBytes  = 1 << 20
)

// compiler runs the case on a model of the database while it writes the plan.
// The model gives the expected result of each step.
type compiler struct {
	c       suite.Case
	mode    Mode
	clients int

	plans []*Plan
	plan  *Plan

	pool        []byte
	keyOffsets  map[string]uint64
	valueNumber uint64

	open        bool
	main        *model
	collections map[string]*model
	dropped     [][]string

	permutations map[[2]int][]int
}

// Compile returns the plans of one case in one durability mode.
// A case with a crash step has one plan for each process. All its plans use the same database.
func Compile(c suite.Case, mode string) ([]*Plan, error) {
	comp := &compiler{
		c: c, clients: 1,
		main:         &model{values: make(map[string]value)},
		collections:  make(map[string]*model),
		permutations: make(map[[2]int][]int),
	}
	var err error
	if comp.mode, err = parseMode(mode); err != nil {
		return nil, err
	}
	longest := 0
	if c.Load != nil {
		longest = c.Load.Value
	}
	for _, step := range c.Steps {
		longest = max(longest, step.Value)
		comp.clients = max(comp.clients, step.Clients)
	}
	comp.pool = randomBytes(max(minimumPoolBytes, 2*longest))
	comp.startPlan()
	if err := comp.compile(); err != nil {
		return nil, fmt.Errorf("%s: %w", c.Name, err)
	}
	return comp.plans, nil
}

func parseMode(mode string) (Mode, error) {
	switch mode {
	case suite.Durable:
		return ModeDurable, nil
	case suite.NoCommitSync:
		return ModeNoCommitSync, nil
	default:
		return 0, fmt.Errorf("unknown durability mode %q", mode)
	}
}

func (comp *compiler) startPlan() {
	comp.plan = &Plan{Blob: slices.Clone(comp.pool)}
	comp.keyOffsets = make(map[string]uint64)
	comp.plans = append(comp.plans, comp.plan)
}

func (comp *compiler) compile() error {
	steps := comp.c.Steps
	if load := comp.c.Load; load != nil {
		steps = slices.Concat([]suite.Step{
			{Op: "open", Mode: suite.Durable},
			{Op: "put-batch", Keys: load.Records, Batch: min(loadBatchKeys, loadBatchKeyBytes/max(1, comp.c.Keys.Size)), Value: load.Value},
			{Op: "close"},
			{Op: "open"},
		}, steps)
	}
	timed := 0
	for _, step := range steps {
		if step.Time == "main" {
			timed++
		}
		if err := comp.step(step); err != nil {
			return fmt.Errorf("step %q: %w", step.Op, err)
		}
	}
	if timed == 0 && comp.c.Workload != "conformance" {
		return errors.New("no step has the main timer")
	}
	if !comp.open {
		return errors.New("the last step must leave the database open, so that the driver can check its content")
	}
	comp.verify()
	return nil
}

func (comp *compiler) step(step suite.Step) error {
	if comp.open == (step.Op == "open") {
		return fmt.Errorf("the database is open: %t", comp.open)
	}
	info := StepInfo{Timer: step.Time, Label: step.Label, Calls: 1}
	result := Step{Clients: uint32(max(1, step.Clients))}
	if step.Time != "" {
		result.Flags |= StepTimed
	}
	switch step.Op {
	case "open":
		comp.open = true
		result.Kind, result.Mode, result.Clients = StepOpen, comp.mode, uint32(comp.clients)
		if step.Mode != "" {
			mode, err := parseMode(step.Mode)
			if err != nil {
				return err
			}
			result.Mode = mode
		}
	case "close":
		comp.open = false
		result.Kind = StepClose
	case "snapshot":
		result.Kind = StepSnapshot
	case "crash":
		comp.open = false
		comp.plan.Crashes = true
		comp.add(Step{Kind: StepCrash}, info)
		comp.startPlan()
		return nil
	default:
		return comp.run(step, result, info)
	}
	comp.add(result, info)
	return nil
}

func (comp *compiler) add(step Step, info StepInfo) {
	comp.plan.Steps = append(comp.plan.Steps, step)
	comp.plan.Info = append(comp.plan.Info, info)
}

// run compiles the calls of one step and computes their expected results.
func (comp *compiler) run(step suite.Step, result Step, info StepInfo) error {
	first := len(comp.plan.Ops)
	calls, err := comp.calls(step)
	if err != nil {
		return err
	}
	if len(calls) == 0 {
		return errors.New("the step has no calls")
	}
	clients := int(result.Clients)
	if clients > 1 && step.Then != "" {
		return errors.New("a step with \"then\" needs one client")
	}
	writer := make(map[string]int) // Client that writes each key.
	reads, writes := false, false
	scans := make(map[string]expectation)
	info.Calls = 0
	client := 0
	for index, call := range calls {
		// Client c makes the calls from count*c/clients up to count*(c+1)/clients.
		for index >= len(calls)*(client+1)/clients {
			client++
		}
		if !call.follows {
			info.Calls++
		}
		info.Keys += len(call.reads) + len(call.writes)
		reads = reads || len(call.reads) > 0
		if call.changes() {
			writes = true
			clear(scans)
			if clients > 1 {
				for _, key := range call.changedKeys() {
					if other, ok := writer[key]; ok && other != client {
						return fmt.Errorf("clients %d and %d both change key %x, so the final value is not known", other, client, key)
					}
					writer[key] = client
				}
			}
		}
		expected, err := comp.apply(call, scans)
		if err != nil {
			return err
		}
		result.Entries += expected.entries
		result.Checksum += expected.checksum
		if call.kind == OpScanPrefix || call.kind == OpScanRange {
			info.Keys += int(expected.entries)
		}
		comp.encode(call)
	}
	result.Kind = StepRun
	result.First, result.Count = uint32(first), uint32(len(calls))
	if step.Latency {
		if step.Time != "main" {
			return errors.New("latency needs the main timer")
		}
		result.Flags |= StepLatency
	}
	if clients == 1 || !reads || !writes {
		result.Flags |= StepChecksum
	}
	comp.add(result, info)
	return nil
}

// verify adds checks of the complete final content.
func (comp *compiler) verify() {
	if len(comp.collections) == 0 {
		first := len(comp.plan.Items)
		for _, key := range comp.main.keys() {
			comp.item(key, comp.main.values[key])
		}
		comp.add(Step{Kind: StepVerify, First: uint32(first), Count: uint32(len(comp.main.values)), Entries: uint64(len(comp.main.values))}, StepInfo{})
	}
	var calls []call
	for _, name := range slices.Sorted(maps.Keys(comp.collections)) {
		collection := comp.collections[name]
		for _, key := range collection.keys() {
			calls = append(calls, call{kind: OpCollectionGet, path: collection.path, reads: []string{key}})
		}
	}
	for _, path := range comp.dropped {
		calls = append(calls, call{kind: OpBucketExists, path: path})
	}
	if len(calls) == 0 {
		return
	}
	step := Step{Kind: StepRun, Clients: 1, First: uint32(len(comp.plan.Ops)), Count: uint32(len(calls)), Flags: StepChecksum}
	for _, call := range calls {
		expected, _ := comp.apply(call, nil)
		step.Entries += expected.entries
		step.Checksum += expected.checksum
		comp.encode(call)
	}
	comp.add(step, StepInfo{})
}

func (comp *compiler) encode(c call) {
	op := Op{Kind: c.kind, FirstItem: uint32(len(comp.plan.Items)), Limit: uint32(c.limit)}
	if c.reverse {
		op.Flags |= OpReverse
	}
	for _, part := range c.path {
		comp.item(part, value{length: NoValue})
	}
	op.PathItems = uint32(len(c.path))
	if c.kind == OpScanPrefix || c.kind == OpScanRange {
		// A scan has one item. Its key is the prefix or the first key, and its value is the end key.
		end := value{length: NoValue}
		if c.bounded {
			end = value{offset: comp.key(c.end), length: uint32(len(c.end))}
		}
		comp.item(c.start, end)
		op.ReadItems = 1
	}
	for _, key := range c.reads {
		comp.item(key, value{length: NoValue})
	}
	op.ReadItems += uint32(len(c.reads))
	for _, write := range c.writes {
		comp.item(write.key, write.value)
	}
	op.WriteItems = uint32(len(c.writes))
	comp.plan.Ops = append(comp.plan.Ops, op)
}

func (comp *compiler) item(key string, v value) {
	comp.plan.Items = append(comp.plan.Items, Item{KeyOffset: comp.key(key), KeyLength: uint32(len(key)), ValueOffset: v.offset, ValueLength: v.length})
}

// key stores each different key once.
func (comp *compiler) key(key string) uint64 {
	offset, ok := comp.keyOffsets[key]
	if !ok {
		offset = uint64(len(comp.plan.Blob))
		comp.plan.Blob = append(comp.plan.Blob, key...)
		comp.keyOffsets[key] = offset
	}
	return offset
}
