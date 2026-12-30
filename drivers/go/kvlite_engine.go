package main

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Issaminu/kvlite"
)

type kvliteEngine struct {
	db *kvlite.DB
}

// openKVLiteEngine applies the log limit. KVLite has no cache of its own, and it always uses the page size of the operating system.
func openKVLiteEngine(path string, mode DurabilityMode, settings Settings) (Engine, error) {
	synchronous, err := kvliteSync(mode)
	if err != nil {
		return nil, err
	}
	db, err := kvlite.Open(path, 0600, &kvlite.Options{Synchronous: synchronous, CheckpointThresholdBytes: uint64(settings.LogBytes)})
	if err != nil {
		return nil, err
	}
	engine := &kvliteEngine{db: db}
	if err := engine.ensureBucket(); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return engine, nil
}

func kvliteSync(mode DurabilityMode) (kvlite.Sync, error) {
	switch mode {
	case DurabilityDurable:
		return kvlite.SyncFull, nil
	case DurabilityNoCommitSync:
		return kvlite.SyncNone, nil
	default:
		return kvlite.SyncDefault, fmt.Errorf("unsupported KVLite durability mode %q", mode)
	}
}

func (engine *kvliteEngine) ensureBucket() error {
	err := engine.db.View(func(tx *kvlite.Tx) error {
		_, err := tx.Bucket(benchmarkBucketName)
		return err
	})
	if err == nil || !errors.Is(err, kvlite.ErrBucketNotFound) {
		return err
	}
	return engine.db.Update(func(tx *kvlite.Tx) error {
		_, err := tx.Bucket(benchmarkBucketName)
		if err == nil {
			return nil
		}
		if !errors.Is(err, kvlite.ErrBucketNotFound) {
			return err
		}
		_, err = tx.CreateBucket(benchmarkBucketName)
		return err
	})
}

func (engine *kvliteEngine) Get(key []byte) ([]byte, error) {
	value, err := engine.db.Get(benchmarkBucketName, key)
	if errors.Is(err, kvlite.ErrKeyNotFound) {
		return nil, ErrKeyNotFound
	}
	return value, err
}

func (engine *kvliteEngine) GetBatch(keys [][]byte) ([][]byte, error) {
	return engine.db.GetBatch(benchmarkBucketName, keys)
}

func (engine *kvliteEngine) Put(key, value []byte) error {
	return engine.db.Put(benchmarkBucketName, key, value)
}

func (engine *kvliteEngine) PutBatch(pairs []Pair) error {
	return engine.db.PutBatch(benchmarkBucketName, pairs)
}

func (engine *kvliteEngine) Delete(key []byte) error {
	return engine.db.Delete(benchmarkBucketName, key)
}

func (engine *kvliteEngine) DeleteBatch(keys [][]byte) error {
	return engine.db.DeleteBatch(benchmarkBucketName, keys)
}

func (engine *kvliteEngine) Sync() error {
	return engine.db.Sync()
}

func (engine *kvliteEngine) CreateBucket(name []byte, pairs []Pair) error {
	return engine.db.Update(func(tx *kvlite.Tx) error {
		bucket, err := tx.CreateBucket(name)
		if err != nil {
			return err
		}
		for _, pair := range pairs {
			if err := bucket.Put(pair.Key, pair.Value); err != nil {
				return err
			}
		}
		return nil
	})
}

func (engine *kvliteEngine) DeleteBucket(name []byte) error {
	return engine.db.DeleteBucket(name)
}

func (engine *kvliteEngine) BucketExists(name []byte) (bool, error) {
	var exists bool
	err := engine.db.View(func(tx *kvlite.Tx) error {
		_, err := tx.Bucket(name)
		if errors.Is(err, kvlite.ErrBucketNotFound) {
			return nil
		}
		exists = err == nil
		return err
	})
	return exists, err
}

func (engine *kvliteEngine) Transaction(keys [][]byte, pairs []Pair) ([][]byte, error) {
	var values [][]byte
	err := engine.db.Update(func(tx *kvlite.Tx) error {
		bucket, err := tx.Bucket(benchmarkBucketName)
		if err != nil {
			return err
		}
		values, err = bucket.GetBatch(keys)
		if err != nil {
			return err
		}
		for index := range values {
			values[index] = bytes.Clone(values[index])
		}
		return bucket.PutBatch(pairs)
	})
	if err != nil {
		return nil, err
	}
	return values, nil
}

func (engine *kvliteEngine) ScanPrefix(prefix []byte, visit func([]byte, []byte) error) error {
	return engine.db.View(func(tx *kvlite.Tx) error {
		bucket, err := tx.Bucket(benchmarkBucketName)
		if err != nil {
			return err
		}
		return bucket.ScanPrefix(prefix, visit)
	})
}

func (engine *kvliteEngine) ScanRange(start, end []byte, reverse bool, limit int, visit func([]byte, []byte) error) error {
	return engine.db.View(func(tx *kvlite.Tx) error {
		bucket, err := tx.Bucket(benchmarkBucketName)
		if err != nil {
			return err
		}
		if reverse && limit == 0 && len(start) == 0 && len(end) == 0 {
			return bucket.ScanReverse(visit)
		}
		if !reverse && limit == 0 {
			return bucket.ScanRange(start, end, visit)
		}
		cursor, err := bucket.Cursor()
		if err != nil {
			return err
		}
		var key, value []byte
		if reverse {
			key, value, err = cursor.Last()
		} else {
			key, value, err = cursor.Seek(start)
		}
		for visited := 0; err == nil && key != nil; visited++ {
			if limit > 0 && visited >= limit {
				break
			}
			if !reverse && len(end) > 0 && bytes.Compare(key, end) >= 0 {
				break
			}
			if reverse && len(start) > 0 && bytes.Compare(key, start) < 0 {
				break
			}
			if err := visit(key, value); err != nil {
				return err
			}
			if reverse {
				key, value, err = cursor.Prev()
			} else {
				key, value, err = cursor.Next()
			}
		}
		return err
	})
}

func (engine *kvliteEngine) StorageStats() (StorageStats, error) {
	primaryBytes, err := fileSize(engine.db.Path())
	if err != nil {
		return StorageStats{}, err
	}
	logBytes, err := fileSize(engine.db.Path() + "-wal")
	if err != nil {
		return StorageStats{}, err
	}
	primaryAllocated, hasPrimaryAllocated, err := fileAllocatedBytes(engine.db.Path())
	if err != nil {
		return StorageStats{}, err
	}
	logAllocated, hasLogAllocated, err := fileAllocatedBytes(engine.db.Path() + "-wal")
	if err != nil {
		return StorageStats{}, err
	}
	runtimeStats, err := engine.db.Stats()
	if err != nil {
		return StorageStats{}, err
	}
	return StorageStats{
		PrimaryBytes:      primaryBytes,
		LogBytes:          logBytes,
		AllocatedBytes:    primaryAllocated + logAllocated,
		HasAllocatedBytes: hasPrimaryAllocated && hasLogAllocated,
		Counters: map[string]uint64{
			"wal-B":         runtimeStats.WALBytesWritten,
			"wal-commits":   runtimeStats.WALCommitCount,
			"checkpoints":   runtimeStats.CheckpointCount,
			"pages-reused":  runtimeStats.PagesReused,
			"pages-retired": runtimeStats.PagesRetired,
		},
		Gauges: map[string]uint64{
			"allocated-pages":      runtimeStats.AllocatedPageCount,
			"reusable-pages":       runtimeStats.ReusablePageCount,
			"tail-pages-reclaimed": runtimeStats.TailPagesReclaimed,
		},
	}, nil
}

func (engine *kvliteEngine) CreateCollection(path [][]byte) error {
	return engine.db.Update(func(tx *kvlite.Tx) error {
		bucket, err := tx.Bucket(benchmarkBucketName)
		if err != nil {
			return err
		}
		for _, name := range path {
			child, err := bucket.Bucket(name)
			if errors.Is(err, kvlite.ErrBucketNotFound) {
				child, err = bucket.CreateBucket(name)
			}
			if err != nil {
				return err
			}
			bucket = child
		}
		return nil
	})
}

func (engine *kvliteEngine) PutCollectionBatch(path [][]byte, pairs []Pair) error {
	return engine.db.Update(func(tx *kvlite.Tx) error {
		bucket, err := kvliteCollection(tx, path)
		if err != nil {
			return err
		}
		return bucket.PutBatch(pairs)
	})
}

func (engine *kvliteEngine) GetCollection(path [][]byte, key []byte) ([]byte, error) {
	var value []byte
	err := engine.db.View(func(tx *kvlite.Tx) error {
		bucket, err := kvliteCollection(tx, path)
		if err != nil {
			return err
		}
		found, err := bucket.Get(key)
		if errors.Is(err, kvlite.ErrKeyNotFound) {
			return ErrKeyNotFound
		}
		value = bytes.Clone(found)
		return err
	})
	return value, err
}

func kvliteCollection(tx *kvlite.Tx, path [][]byte) (*kvlite.Bucket, error) {
	bucket, err := tx.Bucket(benchmarkBucketName)
	if err != nil {
		return nil, err
	}
	for _, name := range path {
		bucket, err = bucket.Bucket(name)
		if err != nil {
			return nil, err
		}
	}
	return bucket, nil
}

func (engine *kvliteEngine) Close() error { return engine.db.Close() }
