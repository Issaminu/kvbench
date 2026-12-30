package plan

import (
	"errors"
	"fmt"
	"slices"

	"github.com/Issaminu/kvbench/internal/suite"
)

// repeatedKeys is the number of different keys in one batch with the repeat order.
const repeatedKeys = 8

// calls returns the calls of one step in the order in which clients make them.
func (comp *compiler) calls(step suite.Step) ([]call, error) {
	space := step.Space
	if space == 0 {
		space = 1
	}
	records := step.Records
	if records == 0 && comp.c.Load != nil {
		records = comp.c.Load.Records
		if space != 1 && step.Keys > 0 && step.Op != "transaction" {
			// A new key space has only the keys that the step names.
			records = step.Keys + step.Skip
		}
	}
	switch step.Op {
	case "warm-up":
		return comp.warmUp(step), nil
	case "get", "put", "delete", "mixed", "get-batch", "put-batch", "delete-batch", "transaction":
		return comp.keyCalls(step, space, records)
	case "scan-prefix", "scan-range":
		return comp.scanCalls(step, records)
	case "collection-create", "collection-put-batch", "collection-get", "bucket-create", "bucket-delete":
		return comp.collectionCalls(step)
	default:
		return nil, errors.New("unknown operation")
	}
}

// warmUp changes the first record two times.
// The first commit of a new database handle can have one-time costs, for example a directory sync.
func (comp *compiler) warmUp(step suite.Step) []call {
	length := step.Value
	if comp.c.Load != nil {
		length = comp.c.Load.Value
	}
	key := comp.makeKey(1, 0)
	first := comp.newValue(length)
	second := comp.newValue(length)
	return []call{
		{kind: OpPut, writes: []entry{{key, first}}},
		{kind: OpPut, writes: []entry{{key, second}}},
	}
}

func (comp *compiler) keyCalls(step suite.Step, space, records int) ([]call, error) {
	if records < 1 {
		return nil, errors.New("records is required")
	}
	perCall := max(1, step.Batch)
	if step.Op == "transaction" {
		perCall = step.Reads + step.Writes
	}
	count := step.Calls
	if step.Keys > 0 {
		count = max(1, step.Keys/perCall)
		if step.Op == "put-batch" || step.Op == "delete-batch" {
			// Write every key, also when the last batch is not full.
			count = (step.Keys + perCall - 1) / perCall
		}
	}
	if (step.Calls > 0) == (step.Keys > 0) || perCall < 1 {
		return nil, errors.New("set either calls or keys, and a positive batch")
	}
	if step.Batch == 0 && slices.Contains([]string{"get-batch", "put-batch", "delete-batch"}, step.Op) {
		return nil, errors.New("batch is required")
	}
	indexes, err := comp.indexes(step, records, count*perCall, perCall)
	if err != nil {
		return nil, err
	}
	calls := make([]call, 0, count)
	clients := max(1, step.Clients)
	for number := range count {
		batch := indexes[number*perCall : (number+1)*perCall]
		if step.Keys > 0 && (step.Op == "put-batch" || step.Op == "delete-batch") {
			batch = indexes[number*perCall : min((number+1)*perCall, step.Keys)]
		}
		keys := make([]string, len(batch))
		for i, index := range batch {
			position := number*perCall + i
			if position*37%100 < step.MissPercent {
				if keys[i], err = comp.missingKey(step.Miss, index); err != nil {
					return nil, err
				}
				continue
			}
			keys[i] = comp.makeKey(space, index)
		}
		next := call{}
		switch step.Op {
		case "get":
			next = call{kind: OpGet, reads: keys}
		case "get-batch":
			next = call{kind: OpGetBatch, reads: keys}
		case "put":
			next = call{kind: OpPut, writes: comp.entries(keys, step.Value)}
		case "put-batch":
			next = call{kind: OpPutBatch, writes: comp.entries(keys, step.Value)}
		case "delete":
			next = call{kind: OpDelete, reads: keys}
		case "delete-batch":
			next = call{kind: OpDeleteBatch, reads: keys}
		case "transaction":
			next = call{kind: OpTransaction, reads: keys[:step.Reads], writes: comp.entries(keys[step.Reads:], step.Value)}
		case "mixed":
			if number*37%100 < step.ReadPercent {
				next = call{kind: OpGet, reads: keys}
				break
			}
			// Each client changes only its own keys, so the final content does not depend on timing.
			client := 0
			for number >= count*(client+1)/clients {
				client++
			}
			index := batch[0]/clients*clients + client
			if index >= records {
				index = client
			}
			next = call{kind: OpPut, writes: comp.entries([]string{comp.makeKey(space, index)}, step.Value)}
		}
		calls = append(calls, next)
		switch step.Then {
		case "":
		case "sync":
			calls = append(calls, call{kind: OpSync, follows: true})
		case "get":
			calls = append(calls, call{kind: OpGet, reads: keys[:1], follows: true})
		default:
			return nil, fmt.Errorf("unknown \"then\" operation %q", step.Then)
		}
	}
	return calls, nil
}

func (comp *compiler) entries(keys []string, length int) []entry {
	entries := make([]entry, len(keys))
	for i, key := range keys {
		entries[i] = entry{key, comp.newValue(length)}
	}
	return entries
}

// indexes returns the record numbers that a step uses, in order.
func (comp *compiler) indexes(step suite.Step, records, count, batch int) ([]int, error) {
	indexes := make([]int, count)
	permutation := comp.permutation(records, 1)
	for i := range indexes {
		position := i + step.Skip
		switch step.Order {
		case "", "sequential", "shuffled":
			indexes[i] = position % records
		case "random":
			indexes[i] = permutation[position%records]
		case "repeat":
			indexes[i] = permutation[(position/batch*repeatedKeys+position%batch%repeatedKeys)%records]
		case "alternating":
			indexes[i] = position * 2 % records
		case "uniform":
			indexes[i] = int(mix(uint64(position)) % uint64(records))
		case "hot":
			hot := max(1, records/5)
			random := int(mix(uint64(position)) % uint64(records))
			if position%10 < 8 {
				indexes[i] = random % hot
			} else {
				indexes[i] = hot + random%(records-hot)
			}
		default:
			return nil, fmt.Errorf("unknown order %q", step.Order)
		}
	}
	if step.Order == "shuffled" {
		for first := 0; first < count; first += batch {
			group := indexes[first:min(first+batch, count)]
			shuffled := comp.permutation(len(group), first+2)
			original := slices.Clone(group)
			for i, from := range shuffled {
				group[i] = original[from]
			}
		}
	}
	return indexes, nil
}

func (comp *compiler) scanCalls(step suite.Step, records int) ([]call, error) {
	kind := OpScanRange
	if step.Op == "scan-prefix" {
		kind = OpScanPrefix
	}
	scan := call{kind: kind, start: step.Prefix, limit: step.Limit, reverse: step.Reverse}
	perCall := step.Limit
	if step.RangePercent != nil {
		percent := *step.RangePercent
		perCall = records * percent / 100
		switch {
		case kind == OpScanPrefix:
			// The number of digits after the prefix gives the number of records with that prefix.
			start := comp.makeKey(1, 0)
			for size := 1; size < perCall; size *= 10 {
				start = start[:len(start)-1]
			}
			if percent == 100 {
				start = ""
			}
			scan.start = start
		case percent == 0:
			scan.start = comp.makeKey(1, 99_999_999)
			scan.end, scan.bounded = scan.start, true
		case percent < 100:
			scan.start = comp.makeKey(1, 0)
			scan.end, scan.bounded = comp.makeKey(1, perCall), true
		}
	}
	if scan.reverse && scan.bounded {
		return nil, errors.New("a reverse scan cannot have an end key")
	}
	count := step.Calls
	if step.Keys > 0 {
		if step.Calls > 0 || perCall < 1 {
			return nil, errors.New("a scan with keys needs a limit or a range, and no calls")
		}
		count = max(1, step.Keys/perCall)
	}
	calls := slices.Repeat([]call{scan}, count)
	if step.Order != "" {
		// Start each scan at a different key that has enough records after it.
		starts, err := comp.indexes(step, records-step.Limit+1, count, 1)
		if err != nil {
			return nil, err
		}
		for i := range calls {
			calls[i].start = comp.makeKey(1, starts[i])
		}
	}
	return calls, nil
}

func (comp *compiler) collectionCalls(step suite.Step) ([]call, error) {
	if step.Collections < 1 {
		return nil, errors.New("collections is required")
	}
	paths := make([][]string, step.Collections)
	for collection := range paths {
		if step.Op == "bucket-create" || step.Op == "bucket-delete" {
			paths[collection] = []string{fmt.Sprintf("bucket-%03d", collection)}
			continue
		}
		for level := range max(1, step.Depth) {
			paths[collection] = append(paths[collection], fmt.Sprintf("c%03d-l%d", collection, level))
		}
	}
	// Collection c uses key space c+10.
	entries := func(collection, first, count int) []entry {
		keys := make([]string, count)
		for i := range keys {
			keys[i] = comp.makeKey(collection+10, first+i)
		}
		return comp.entries(keys, step.Value)
	}
	var calls []call
	switch step.Op {
	case "collection-create":
		for _, path := range paths {
			calls = append(calls, call{kind: OpCollectionCreate, path: path})
		}
	case "bucket-create":
		for collection, path := range paths {
			calls = append(calls, call{kind: OpBucketCreate, path: path, writes: entries(collection, 0, step.Batch)})
		}
	case "bucket-delete":
		for _, path := range paths {
			calls = append(calls, call{kind: OpBucketDelete, path: path})
		}
	case "collection-put-batch":
		batch := step.Batch
		if batch == 0 {
			batch = step.Keys / len(paths)
		}
		if batch < 1 {
			return nil, errors.New("keys must be at least the number of collections")
		}
		for number := range step.Keys / batch {
			collection := number % len(paths)
			calls = append(calls, call{kind: OpCollectionPutBatch, path: paths[collection], writes: entries(collection, number/len(paths)*batch, batch)})
		}
	case "collection-get":
		perCollection := step.Records / len(paths)
		if perCollection < 1 {
			return nil, errors.New("records must be at least the number of collections")
		}
		for number := range step.Calls {
			collection := number % len(paths)
			key := comp.makeKey(collection+10, number/len(paths)%perCollection)
			calls = append(calls, call{kind: OpCollectionGet, path: paths[collection], reads: []string{key}})
		}
	}
	return calls, nil
}
