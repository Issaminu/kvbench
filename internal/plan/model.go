package plan

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type value struct {
	offset uint64
	length uint32
}

// model is the expected content of one collection.
type model struct {
	path   []string
	values map[string]value
	sorted []string // Empty after a change, until a scan needs it.
}

func (m *model) keys() []string {
	if len(m.sorted) != len(m.values) || m.sorted == nil {
		m.sorted = slices.Sorted(maps.Keys(m.values))
	}
	return m.sorted
}

func (m *model) put(key string, v value) {
	if _, ok := m.values[key]; !ok {
		m.sorted = nil
	}
	m.values[key] = v
}

func (m *model) delete(key string) {
	if _, ok := m.values[key]; ok {
		m.sorted = nil
		delete(m.values, key)
	}
}

type entry struct {
	key   string
	value value
}

// call is one database call before it is encoded.
type call struct {
	kind    OpKind
	path    []string
	reads   []string
	writes  []entry
	start   string
	end     string
	bounded bool // end is a limit. An empty start always means no limit.
	limit   int
	reverse bool
	follows bool // The call is the second half of the call before it.
}

func (c call) changes() bool {
	switch c.kind {
	case OpPut, OpDelete, OpPutBatch, OpDeleteBatch, OpTransaction, OpCollectionCreate, OpCollectionPutBatch, OpBucketCreate, OpBucketDelete:
		return true
	}
	return false
}

func (c call) changedKeys() []string {
	if c.kind == OpDelete || c.kind == OpDeleteBatch {
		return c.reads
	}
	keys := make([]string, len(c.writes))
	for i, write := range c.writes {
		keys[i] = strings.Join(c.path, "/") + write.key
	}
	return keys
}

type expectation struct{ entries, checksum uint64 }

func (e *expectation) add(blob []byte, key string, v value, found bool) {
	if found {
		e.entries++
		e.checksum += Digest([]byte(key), blob[v.offset:v.offset+uint64(v.length)], true)
	} else {
		e.checksum += Digest([]byte(key), nil, false)
	}
}

// Digest is a cheap value that proves that a driver read an entry.
// It uses the lengths and the first and last bytes, so the check costs little in a timed loop.
// Each driver has the same function.
func Digest(key, value []byte, found bool) uint64 {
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

// apply runs a call on the model and returns the result that the driver must see.
func (comp *compiler) apply(c call, scans map[string]expectation) (expectation, error) {
	target := comp.main
	name := strings.Join(c.path, "/")
	if c.path != nil && c.kind != OpCollectionCreate && c.kind != OpBucketCreate && c.kind != OpBucketExists {
		target = comp.collections[name]
		if target == nil {
			return expectation{}, fmt.Errorf("collection %q does not exist", name)
		}
	}
	var expected expectation
	switch c.kind {
	case OpGet, OpGetBatch, OpTransaction, OpCollectionGet:
		for _, key := range c.reads {
			v, found := target.values[key]
			expected.add(comp.pool, key, v, found)
		}
	case OpDelete, OpDeleteBatch:
		for _, key := range c.reads {
			target.delete(key)
		}
	case OpScanPrefix, OpScanRange:
		id := fmt.Sprintf("%d %q %q %t %d %t", c.kind, c.start, c.end, c.bounded, c.limit, c.reverse)
		if known, ok := scans[id]; ok {
			return known, nil
		}
		keys := target.keys()
		first, _ := slices.BinarySearch(keys, c.start)
		keys = keys[first:]
		if c.kind == OpScanRange && c.bounded {
			last, _ := slices.BinarySearch(keys, c.end)
			keys = keys[:last]
		}
		if c.kind == OpScanPrefix {
			if last := slices.IndexFunc(keys, func(key string) bool { return !strings.HasPrefix(key, c.start) }); last >= 0 {
				keys = keys[:last]
			}
		}
		if c.limit > 0 && len(keys) > c.limit {
			if c.reverse {
				keys = keys[len(keys)-c.limit:]
			} else {
				keys = keys[:c.limit]
			}
		}
		for _, key := range keys {
			expected.add(comp.pool, key, target.values[key], true)
		}
		scans[id] = expected
	case OpCollectionCreate, OpBucketCreate:
		target = &model{path: c.path, values: make(map[string]value)}
		comp.collections[name] = target
	case OpBucketDelete:
		delete(comp.collections, name)
		comp.dropped = append(comp.dropped, c.path)
	case OpBucketExists:
		if comp.collections[name] != nil {
			expected.entries++
		}
	}
	for _, write := range c.writes {
		// An engine can skip a write that changes nothing, so such a write would measure no work.
		if old, ok := target.values[write.key]; ok && old == write.value && old.length > 0 {
			return expectation{}, fmt.Errorf("a write does not change key %x", write.key)
		}
		target.put(write.key, write.value)
	}
	return expected, nil
}
