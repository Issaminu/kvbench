package kvbench

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrKeyNotFound means that a read key does not exist.
var ErrKeyNotFound = errors.New("benchmark key not found")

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
	EngineLMDB   EngineKind = "lmdb"
	EngineRedis  EngineKind = "redis"
)

var benchmarkBucketName = []byte("kvbench")

// -----------------------------------------------------------------------------
// REQUIRED BASELINE INTERFACE
// -----------------------------------------------------------------------------

// Engine is the minimal baseline interface every benchmarked database must implement:
// point Get, point Put, and Close.
// Get returns an owned value, or ErrKeyNotFound when the key is missing.
//
// All richer operations are optional capability interfaces defined below and are
// detected automatically at runtime via type assertion (see [DetectCapabilities]).
// Timed benchmark cases skip cleanly for any engine that does not implement the
// capability they measure.
type Engine interface {
	Get(ctx context.Context, key []byte) ([]byte, error)
	Put(ctx context.Context, key, value []byte) error
	Close() error
}

// -----------------------------------------------------------------------------
// OPTIONAL CAPABILITY INTERFACES (ALL AUTO-DETECTED AT RUNTIME)
// -----------------------------------------------------------------------------

// Deleter is an optional capability for single-key deletion.
type Deleter interface {
	Delete(ctx context.Context, key []byte) error
}

// BatchReader is an optional capability for multi-key batch reads.
// GetBatch preserves input order and returns a nil slot for each missing key.
type BatchReader interface {
	GetBatch(ctx context.Context, keys [][]byte) ([][]byte, error)
}

// BatchWriter is an optional capability for multi-key batch writes.
type BatchWriter interface {
	PutBatch(ctx context.Context, pairs []Pair) error
}

// BatchDeleter is an optional capability for multi-key batch deletion.
type BatchDeleter interface {
	DeleteBatch(ctx context.Context, keys [][]byte) error
}

// MixedBatcher is an optional capability for combined read-and-write batches.
type MixedBatcher interface {
	MixedBatch(ctx context.Context, keys [][]byte, pairs []Pair) ([][]byte, error)
}

// PrefixScanner is an optional capability for prefix scanning (and full scanning when prefix is nil).
type PrefixScanner interface {
	ScanPrefix(ctx context.Context, prefix []byte, visit func(key, value []byte) error) error
}

// OrderedScanner is an optional capability for ordered range, reverse, and limited scans.
type OrderedScanner interface {
	VisitOrdered(ctx context.Context, start, end []byte, reverse bool, limit int, visit func(key, value []byte) error) error
}

// Counter is an optional capability for reporting the total number of stored keys.
type Counter interface {
	Count(ctx context.Context) (int, error)
}

// Syncer is an optional capability for explicit storage synchronization.
type Syncer interface {
	Sync(ctx context.Context) error
}

// CollectionEngine is an optional capability for named/nested collections (buckets, databases, or logical prefixes).
type CollectionEngine interface {
	PrepareCollections(ctx context.Context, paths [][][]byte) error
	PutCollectionBatch(ctx context.Context, path [][]byte, pairs []Pair) error
	GetCollection(ctx context.Context, path [][]byte, key []byte) ([]byte, error)
}

// BucketDeleter is an optional capability for native bucket creation and deletion.
type BucketDeleter interface {
	PrepareBucket(ctx context.Context, name []byte, pairs []Pair) error
	DeleteBucket(ctx context.Context, name []byte) error
	BucketExists(ctx context.Context, name []byte) (bool, error)
}

// Validator is an optional capability for post-benchmark storage/durability validation.
type Validator interface {
	Validate(ctx context.Context) error
}

// StorageStatsReporter is an optional capability for reporting storage footprint and engine metrics.
type StorageStatsReporter interface {
	StorageStats(ctx context.Context) (StorageStats, error)
}

// WALStats holds optional WAL write counters reported by WAL-backed engines.
type WALStats struct {
	BytesWritten    uint64
	CommitCount     uint64
	CheckpointCount uint64
}

// AllocationStats holds optional page-allocation counters reported by page-based engines.
type AllocationStats struct {
	AllocatedPages     uint64
	ReusablePages      uint64
	AllocationPages    uint64
	LastPageID         uint64
	PagesReused        uint64
	PagesRetired       uint64
	TailPagesReclaimed uint64
}

// StorageStats holds storage size measurements and optional engine-specific counters.
type StorageStats struct {
	PrimaryBytes      int64
	LogBytes          int64
	MemoryBytes       int64
	AllocatedBytes    int64
	HasAllocatedBytes bool
	WAL               *WALStats
	Allocation        *AllocationStats
}

// EngineCapabilities summarizes which optional capability interfaces an [Engine] implements.
type EngineCapabilities struct {
	Delete       bool
	GetBatch     bool
	PutBatch     bool
	DeleteBatch  bool
	MixedBatch   bool
	ScanPrefix   bool
	OrderedScan  bool
	Count        bool
	Sync         bool
	Collections  bool
	BucketDelete bool
	Validate     bool
	StorageStats bool
}

// DetectCapabilities inspects engine via type assertions and returns all optional capabilities it supports.
func DetectCapabilities(engine Engine) EngineCapabilities {
	if engine == nil {
		return EngineCapabilities{}
	}
	_, hasDelete := engine.(Deleter)
	_, hasGetBatch := engine.(BatchReader)
	_, hasPutBatch := engine.(BatchWriter)
	_, hasDeleteBatch := engine.(BatchDeleter)
	_, hasMixedBatch := engine.(MixedBatcher)
	_, hasScanPrefix := engine.(PrefixScanner)
	_, hasOrderedScan := engine.(OrderedScanner)
	_, hasCount := engine.(Counter)
	_, hasSync := engine.(Syncer)
	_, hasCollections := engine.(CollectionEngine)
	_, hasBucketDelete := engine.(BucketDeleter)
	_, hasValidate := engine.(Validator)
	_, hasStorageStats := engine.(StorageStatsReporter)
	return EngineCapabilities{
		Delete:       hasDelete,
		GetBatch:     hasGetBatch,
		PutBatch:     hasPutBatch,
		DeleteBatch:  hasDeleteBatch,
		MixedBatch:   hasMixedBatch,
		ScanPrefix:   hasScanPrefix,
		OrderedScan:  hasOrderedScan,
		Count:        hasCount,
		Sync:         hasSync,
		Collections:  hasCollections,
		BucketDelete: hasBucketDelete,
		Validate:     hasValidate,
		StorageStats: hasStorageStats,
	}
}

// processIO holds write counters of the benchmark process.
type processIO struct {
	writeCalls          uint64
	storageWrittenBytes uint64
}

type engineOpenOptions struct {
	Kind         EngineKind
	Mode         DurabilityMode
	DataDir      string
	RedisAddr    string
	RedisFlushDB bool
	ClientCount  int
}

func openEngine(ctx context.Context, options engineOpenOptions) (Engine, error) {
	switch options.Kind {
	case EngineKVLite:
		return openKVLiteEngine(filepath.Join(options.DataDir, "kvlite.db"), options.Mode)
	case EngineBBolt:
		return openBBoltEngine(filepath.Join(options.DataDir, "bbolt.db"), options.Mode, options.ClientCount)
	case EngineLMDB:
		return openLMDBEngine(filepath.Join(options.DataDir, "lmdb.db"), options.Mode)
	case EngineRedis:
		return openRedisEngine(ctx, options.RedisAddr, options.Mode, options.ClientCount, options.RedisFlushDB)
	default:
		return nil, fmt.Errorf("unknown benchmark engine %q", options.Kind)
	}
}

// loadPairs populates fixture data, using PutBatch when the engine supports [BatchWriter]
// and falling back to individual Put calls for minimal engines.
func loadPairs(ctx context.Context, engine Engine, pairs []Pair, batchSize int) error {
	if batchSize < 1 {
		batchSize = 1
	}
	if writer, ok := engine.(BatchWriter); ok && batchSize > 1 {
		for start := 0; start < len(pairs); start += batchSize {
			end := min(start+batchSize, len(pairs))
			if err := writer.PutBatch(ctx, pairs[start:end]); err != nil {
				return fmt.Errorf("load pairs %d..%d: %w", start, end, err)
			}
		}
		return nil
	}
	for i, pair := range pairs {
		if err := engine.Put(ctx, pair.Key, pair.Value); err != nil {
			return fmt.Errorf("load pair %d: %w", i, err)
		}
	}
	return nil
}

// validateEngine runs post-benchmark integrity checks if engine implements [Validator].
func validateEngine(ctx context.Context, engine Engine) error {
	if v, ok := engine.(Validator); ok {
		return v.Validate(ctx)
	}
	return nil
}

// readStorageStats returns storage stats if engine implements [StorageStatsReporter].
func readStorageStats(ctx context.Context, engine Engine) (StorageStats, bool, error) {
	reporter, ok := engine.(StorageStatsReporter)
	if !ok {
		return StorageStats{}, false, nil
	}
	stats, err := reporter.StorageStats(ctx)
	return stats, true, err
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
