package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"
)

// snapshot holds the counters and sizes at one moment.
type snapshot struct {
	Counters map[string]uint64 `json:"counters"`
	Gauges   map[string]uint64 `json:"gauges"`
}

// stepResult is the raw measurement of one step. The runner computes all metrics from it.
type stepResult struct {
	Step        int       `json:"step"`
	Nanoseconds int64     `json:"nanoseconds"`
	Before      *snapshot `json:"before,omitempty"`
	After       *snapshot `json:"after,omitempty"`
}

// driver replays one plan on one engine.
type driver struct {
	plan      *plan
	kind      EngineKind
	dataDir   string
	settings  Settings
	profile   *profile
	latencies []int64 // Time of each call of the step with latencies.

	peakMemory uint64 // Largest resident memory at the end of the last timed step, or 0 if it is not known.

	engine      Engine
	deleter     Deleter
	reader      BatchReader
	writer      BatchWriter
	remover     BatchDeleter
	transactor  Transactor
	prefixes    PrefixScanner
	ranges      RangeScanner
	syncer      Syncer
	collections CollectionEngine
	buckets     BucketEngine
}

func (d *driver) run() ([]stepResult, error) {
	var results []stepResult
	for number := range d.plan.steps {
		step := &d.plan.steps[number]
		result, err := d.step(step)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("step %d: %w", number, err), d.close())
		}
		if result != nil {
			result.Step = number
			results = append(results, *result)
		}
	}
	return results, d.close()
}

func (d *driver) step(step *step) (*stepResult, error) {
	var work, check func() error
	switch step.kind {
	case stepOpen:
		mode := DurabilityDurable
		if step.mode == 2 {
			mode = DurabilityNoCommitSync
		}
		work = func() error { return d.open(mode, int(step.clients)) }
	case stepClose:
		work = d.close
	case stepRun:
		work, check = d.prepareRun(step)
	case stepVerify:
		return nil, d.verify(step)
	case stepSnapshot:
		after, err := d.snapshot()
		return &stepResult{After: after}, err
	case stepCrash:
		return nil, killThisProcess()
	default:
		return nil, fmt.Errorf("unknown step kind %d", step.kind)
	}
	if step.flags&stepTimed == 0 {
		if err := work(); err != nil {
			return nil, err
		}
		return nil, d.check(check)
	}
	before, err := d.snapshot()
	if err != nil {
		return nil, err
	}
	// Collect the garbage of the untimed steps, so the timed step does not pay for it.
	runtime.GC()
	if err := d.profile.start(); err != nil {
		return nil, err
	}
	start := time.Now()
	err = work()
	elapsed := time.Since(start)
	if err != nil {
		return nil, err
	}
	// Read the peak before the checks, because they read the complete database.
	d.peakMemory = readPeakMemory()
	after, err := d.snapshot()
	if err != nil {
		return nil, err
	}
	return &stepResult{Nanoseconds: elapsed.Nanoseconds(), Before: before, After: after}, d.check(check)
}

func (d *driver) open(mode DurabilityMode, clients int) error {
	engine, err := openEngine(d.kind, d.dataDir, mode, clients, d.settings)
	if err != nil {
		return err
	}
	d.engine = engine
	d.deleter, _ = engine.(Deleter)
	d.reader, _ = engine.(BatchReader)
	d.writer, _ = engine.(BatchWriter)
	d.remover, _ = engine.(BatchDeleter)
	d.transactor, _ = engine.(Transactor)
	d.prefixes, _ = engine.(PrefixScanner)
	d.ranges, _ = engine.(RangeScanner)
	d.syncer, _ = engine.(Syncer)
	d.collections, _ = engine.(CollectionEngine)
	d.buckets, _ = engine.(BucketEngine)
	return nil
}

func (d *driver) close() error {
	if d.engine == nil {
		return nil
	}
	engine := d.engine
	d.engine = nil
	return engine.Close()
}

// check runs the check of a step, if it has one, and then checks the engine settings.
func (d *driver) check(check func() error) error {
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	if validator, ok := d.engine.(Validator); ok {
		return validator.Validate()
	}
	return nil
}

func (d *driver) snapshot() (*snapshot, error) {
	result := &snapshot{Counters: make(map[string]uint64), Gauges: make(map[string]uint64)}
	if reporter, ok := d.engine.(StorageStatsReporter); ok {
		stats, err := reporter.StorageStats()
		if err != nil {
			return nil, err
		}
		for name, value := range stats.Counters {
			result.Counters[name] = value
		}
		for name, value := range stats.Gauges {
			result.Gauges[name] = value
		}
		result.Gauges["primary-B"] = uint64(stats.PrimaryBytes)
		result.Gauges["log-B"] = uint64(stats.LogBytes)
		if stats.HasAllocatedBytes {
			result.Gauges["os-allocated-B"] = uint64(stats.AllocatedBytes)
		}
	}
	if io, ok := readProcessIO(); ok {
		result.Counters["write-calls"] = io.writeCalls
		result.Counters["storage-written-B"] = io.storageWrittenBytes
	}
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	result.Counters["go-alloc-B"] = memory.TotalAlloc
	result.Counters["go-allocs"] = memory.Mallocs
	return result, nil
}

// client holds the results of one client of a run step.
type client struct {
	entries, checksum uint64
	err               error
}

// prepareRun builds the arguments of the calls before the timer starts, and returns the timed work and the check of its results.
func (d *driver) prepareRun(step *step) (work, check func() error) {
	ops := d.plan.ops[step.first : step.first+step.count]
	arguments := d.arguments(ops)
	var latencies []int64
	if step.flags&stepLatency != 0 {
		latencies = make([]int64, len(ops))
	}
	clients := make([]client, step.clients)
	runClient := func(number int) {
		first := len(ops) * number / len(clients)
		last := len(ops) * (number + 1) / len(clients)
		var result client
		if latencies == nil {
			d.runOps(ops[first:last], arguments, &result)
		} else {
			d.runOpsWithLatency(ops[first:last], arguments, latencies[first:last], &result)
		}
		clients[number] = result
	}
	work = func() error { runClient(0); return nil }
	if len(clients) > 1 {
		// The clients exist before the timer starts.
		start := make(chan struct{})
		var ready, done sync.WaitGroup
		ready.Add(len(clients))
		for number := range clients {
			done.Go(func() {
				ready.Done()
				<-start
				runClient(number)
			})
		}
		ready.Wait()
		work = func() error { close(start); done.Wait(); return nil }
	}
	return work, func() error { return d.checkRun(step, clients, latencies) }
}

func (d *driver) checkRun(step *step, clients []client, latencies []int64) error {
	var total client
	for _, client := range clients {
		if client.err != nil {
			return client.err
		}
		total.entries += client.entries
		total.checksum += client.checksum
	}
	if total.entries != step.entries {
		return fmt.Errorf("the calls returned %d entries, want %d", total.entries, step.entries)
	}
	if step.flags&stepChecksum != 0 && total.checksum != step.checksum {
		return fmt.Errorf("the checksum of the returned entries is %#x, want %#x", total.checksum, step.checksum)
	}
	if latencies != nil {
		d.latencies = latencies
	}
	return nil
}

func writeLatencies(path string, latencies []int64) error {
	data := make([]byte, 0, len(latencies)*8)
	for _, latency := range latencies {
		data = binary.LittleEndian.AppendUint64(data, uint64(latency))
	}
	return os.WriteFile(path, data, 0600)
}

// callArguments holds the Go slices of the calls that take lists.
// Calls with one key take their slices from the plan, so large plans do not give the garbage collector more pointers.
type callArguments struct {
	firstItem uint32
	keys      [][]byte
	pairs     []Pair
}

func (d *driver) arguments(ops []op) *callArguments {
	arguments := &callArguments{}
	needed := false
	for i := range ops {
		switch ops[i].kind {
		case opGetBatch, opPutBatch, opDeleteBatch, opTransaction, opCollectionCreate, opCollectionPutBatch, opCollectionGet, opBucketCreate, opBucketDelete, opBucketExists:
			needed = true
		}
	}
	if !needed {
		return arguments
	}
	last := &ops[len(ops)-1]
	arguments.firstItem = ops[0].firstItem
	count := last.firstItem + last.pathItems + last.readItems + last.writeItems - arguments.firstItem
	arguments.keys = make([][]byte, count)
	arguments.pairs = make([]Pair, count)
	for i := range count {
		index := arguments.firstItem + i
		arguments.keys[i] = d.plan.key(index)
		arguments.pairs[i] = Pair{Key: d.plan.key(index), Value: d.plan.value(index)}
	}
	return arguments
}

func (d *driver) runOps(ops []op, arguments *callArguments, result *client) {
	for i := range ops {
		if err := d.call(&ops[i], arguments, result); err != nil {
			result.err = err
			return
		}
	}
}

func (d *driver) runOpsWithLatency(ops []op, arguments *callArguments, latencies []int64, result *client) {
	for i := range ops {
		start := time.Now()
		err := d.call(&ops[i], arguments, result)
		latencies[i] = time.Since(start).Nanoseconds()
		if err != nil {
			result.err = err
			return
		}
	}
}

// call makes one database call and adds the entries that it returns to result.
func (d *driver) call(op *op, arguments *callArguments, result *client) error {
	switch op.kind {
	case opGet:
		key := d.plan.key(op.firstItem)
		value, err := d.engine.Get(key)
		return result.addRead(key, value, err)
	case opPut:
		return d.engine.Put(d.plan.key(op.firstItem), d.plan.value(op.firstItem))
	case opDelete:
		return d.deleter.Delete(d.plan.key(op.firstItem))
	case opScanPrefix:
		return d.prefixes.ScanPrefix(d.plan.key(op.firstItem), result.visit)
	case opScanRange:
		return d.ranges.ScanRange(d.plan.key(op.firstItem), d.plan.value(op.firstItem), op.flags&opReverse != 0, int(op.limit), result.visit)
	case opSync:
		return d.syncer.Sync()
	}

	first := op.firstItem - arguments.firstItem
	path := arguments.keys[first : first+op.pathItems]
	first += op.pathItems
	keys := arguments.keys[first : first+op.readItems]
	first += op.readItems
	pairs := arguments.pairs[first : first+op.writeItems]
	switch op.kind {
	case opGetBatch:
		values, err := d.reader.GetBatch(keys)
		return result.addBatch(keys, values, err)
	case opPutBatch:
		return d.writer.PutBatch(pairs)
	case opDeleteBatch:
		return d.remover.DeleteBatch(keys)
	case opTransaction:
		values, err := d.transactor.Transaction(keys, pairs)
		return result.addBatch(keys, values, err)
	case opCollectionCreate:
		return d.collections.CreateCollection(path)
	case opCollectionPutBatch:
		return d.collections.PutCollectionBatch(path, pairs)
	case opCollectionGet:
		value, err := d.collections.GetCollection(path, keys[0])
		return result.addRead(keys[0], value, err)
	case opBucketCreate:
		return d.buckets.CreateBucket(path[0], pairs)
	case opBucketDelete:
		return d.buckets.DeleteBucket(path[0])
	case opBucketExists:
		exists, err := d.buckets.BucketExists(path[0])
		if exists {
			result.entries++
		}
		return err
	default:
		return fmt.Errorf("unknown operation kind %d", op.kind)
	}
}

func (result *client) visit(key, value []byte) error {
	result.entries++
	result.checksum += digest(key, value, true)
	return nil
}

func (result *client) addRead(key, value []byte, err error) error {
	if errors.Is(err, ErrKeyNotFound) {
		result.checksum += digest(key, nil, false)
		return nil
	}
	if err != nil {
		return err
	}
	return result.visit(key, value)
}

func (result *client) addBatch(keys, values [][]byte, err error) error {
	if err != nil {
		return err
	}
	if len(values) != len(keys) {
		return fmt.Errorf("a batch read returned %d values for %d keys", len(values), len(keys))
	}
	for i, value := range values {
		if value == nil {
			result.checksum += digest(keys[i], nil, false)
			continue
		}
		result.entries++
		result.checksum += digest(keys[i], value, true)
	}
	return nil
}

// digest is the function that docs/driver-protocol.md defines.
func digest(key, value []byte, found bool) uint64 {
	const prime = 1_099_511_628_211
	digest := uint64(len(key)) * prime
	if len(key) > 0 {
		digest = (digest ^ uint64(key[0])) * prime
		digest = (digest ^ uint64(key[len(key)-1])) * prime
	}
	if !found {
		return digest
	}
	digest = (digest ^ uint64(len(value)+1)) * prime
	if len(value) > 0 {
		digest = (digest ^ uint64(value[0])) * prime
		digest = (digest ^ uint64(value[len(value)-1])) * prime
	}
	return digest
}

// verify compares every stored entry with the expected content, in key order.
func (d *driver) verify(step *step) error {
	next := step.first
	last := step.first + step.count
	check := func(key, value []byte) error {
		if next == last {
			return fmt.Errorf("the database has the unexpected key %x", key)
		}
		if want := d.plan.key(next); !bytes.Equal(key, want) {
			return fmt.Errorf("the database has key %x, want %x", key, want)
		}
		if !bytes.Equal(value, d.plan.value(next)) {
			return fmt.Errorf("the value of key %x is wrong", key)
		}
		next++
		return nil
	}
	if d.ranges != nil {
		if err := d.ranges.ScanRange(nil, nil, false, 0, check); err != nil {
			return err
		}
	} else {
		for index := step.first; index < last; index++ {
			value, err := d.engine.Get(d.plan.key(index))
			if err == nil {
				err = check(d.plan.key(index), value)
			}
			if err != nil {
				return err
			}
		}
	}
	if next != last {
		return fmt.Errorf("the database has %d entries, want %d", next-step.first, step.count)
	}
	return nil
}
