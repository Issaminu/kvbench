package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Issaminu/kvlite"
)

// ErrKeyNotFound means that a read key does not exist.
var ErrKeyNotFound = errors.New("benchmark key not found")

// Pair contains one key and one value for a benchmark operation.
type Pair = kvlite.KeyValue

// DurabilityMode selects the write acknowledgement rule for an engine.
type DurabilityMode string

const (
	// DurabilityDurable waits for the engine's required storage sync before a successful write returns.
	DurabilityDurable DurabilityMode = "durable"
	// DurabilityNoCommitSync lets a successful write return without waiting for an engine-requested storage sync.
	DurabilityNoCommitSync DurabilityMode = "no-commit-sync"
)

// EngineKind identifies one database adapter.
type EngineKind string

const (
	EngineKVLite EngineKind = "kvlite"
	EngineBBolt  EngineKind = "bbolt"
	EnginePebble EngineKind = "pebble"
	EngineBadger EngineKind = "badger"
)

var engineKinds = []EngineKind{EngineKVLite, EngineBBolt, EnginePebble, EngineBadger}

// filterBitsPerKey is the size of the Bloom filters of every LSM engine.
const filterBitsPerKey = 10

// Settings holds the limits that every engine must use. A zero value selects the default of the engine.
type Settings struct {
	PageBytes  int
	CacheBytes int
	LogBytes   int
}

var benchmarkBucketName = []byte("kvbench")

// Engine is the minimal interface of every database.
// Get returns an owned value, or ErrKeyNotFound when the key is missing.
// All other operations are optional interfaces, and supportedOperations finds them.
type Engine interface {
	Get(key []byte) ([]byte, error)
	Put(key, value []byte) error
	Close() error
}

// Deleter is an optional capability for single-key deletion.
type Deleter interface {
	Delete(key []byte) error
}

// BatchReader is an optional capability for multi-key batch reads.
// GetBatch preserves input order and returns a nil slot for each missing key.
type BatchReader interface {
	GetBatch(keys [][]byte) ([][]byte, error)
}

// BatchWriter is an optional capability for multi-key batch writes.
type BatchWriter interface {
	PutBatch(pairs []Pair) error
}

// BatchDeleter is an optional capability for multi-key batch deletion.
type BatchDeleter interface {
	DeleteBatch(keys [][]byte) error
}

// Transactor is an optional capability for reads and then writes in one write transaction.
// Transaction returns a nil slot for each missing key.
type Transactor interface {
	Transaction(keys [][]byte, pairs []Pair) ([][]byte, error)
}

// PrefixScanner is an optional capability for prefix scans.
type PrefixScanner interface {
	ScanPrefix(prefix []byte, visit func(key, value []byte) error) error
}

// RangeScanner is an optional capability for ordered range, reverse, and limited scans.
type RangeScanner interface {
	ScanRange(start, end []byte, reverse bool, limit int, visit func(key, value []byte) error) error
}

// Syncer is an optional capability for explicit storage synchronization.
type Syncer interface {
	Sync() error
}

// CollectionEngine is an optional capability for nested buckets or named databases.
type CollectionEngine interface {
	CreateCollection(path [][]byte) error
	PutCollectionBatch(path [][]byte, pairs []Pair) error
	GetCollection(path [][]byte, key []byte) ([]byte, error)
}

// BucketEngine is an optional capability for creation and deletion of whole buckets.
type BucketEngine interface {
	CreateBucket(name []byte, pairs []Pair) error
	DeleteBucket(name []byte) error
	BucketExists(name []byte) (bool, error)
}

// Validator is an optional capability that checks the runtime settings of the engine.
type Validator interface {
	Validate() error
}

// StorageStatsReporter is an optional capability for storage sizes and engine counters.
type StorageStatsReporter interface {
	StorageStats() (StorageStats, error)
}

// StorageStats holds storage sizes and optional counters.
type StorageStats struct {
	PrimaryBytes      int64
	LogBytes          int64
	AllocatedBytes    int64
	HasAllocatedBytes bool
	Counters          map[string]uint64 // Totals that only increase.
	Gauges            map[string]uint64 // Current values.
}

// supportedOperations returns the plan operations that engine supports.
func supportedOperations(engine Engine) []string {
	operations := []string{"get", "put"}
	add := func(supported bool, names ...string) {
		if supported {
			operations = append(operations, names...)
		}
	}
	_, ok := engine.(Deleter)
	add(ok, "delete")
	_, ok = engine.(BatchReader)
	add(ok, "get-batch")
	_, ok = engine.(BatchWriter)
	add(ok, "put-batch")
	_, ok = engine.(BatchDeleter)
	add(ok, "delete-batch")
	_, ok = engine.(Transactor)
	add(ok, "transaction")
	_, ok = engine.(PrefixScanner)
	add(ok, "scan-prefix")
	_, ok = engine.(RangeScanner)
	add(ok, "scan-range")
	_, ok = engine.(Syncer)
	add(ok, "sync")
	_, ok = engine.(CollectionEngine)
	add(ok, "collection-create", "collection-put-batch", "collection-get")
	_, ok = engine.(BucketEngine)
	add(ok, "bucket-create", "bucket-delete", "bucket-exists")
	return operations
}

// processIO holds write counters of this process.
type processIO struct {
	writeCalls          uint64
	storageWrittenBytes uint64
}

// openEngine opens the database of kind in dataDir. clients is the largest number of clients of the case.
func openEngine(kind EngineKind, dataDir string, mode DurabilityMode, clients int, settings Settings) (Engine, error) {
	path := filepath.Join(dataDir, string(kind)+".db")
	var engine Engine
	var err error
	switch kind {
	case EngineKVLite:
		engine, err = openKVLiteEngine(path, mode, settings)
	case EngineBBolt:
		engine, err = openBBoltEngine(path, mode, clients, settings)
	case EnginePebble:
		engine, err = openPebbleEngine(path, mode, settings)
	case EngineBadger:
		engine, err = openBadgerEngine(path, mode, settings)
	default:
		return nil, fmt.Errorf("unknown engine %q", kind)
	}
	return engine, err
}

func fileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}
