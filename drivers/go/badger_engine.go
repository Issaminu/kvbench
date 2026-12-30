package main

import (
	"bytes"
	"errors"

	"github.com/dgraph-io/badger/v4"
	"github.com/dgraph-io/badger/v4/options"
)

// badgerEngine has no collections, because Badger does not have them.
type badgerEngine struct {
	db   *badger.DB
	path string
}

func openBadgerEngine(path string, mode DurabilityMode, settings Settings) (Engine, error) {
	config := badger.DefaultOptions(path).
		WithLogger(nil).
		WithSyncWrites(mode == DurabilityDurable).
		WithCompression(options.None)
	if settings != (Settings{}) {
		config = config.
			WithBlockSize(settings.PageBytes).
			WithBlockCacheSize(int64(settings.CacheBytes)).
			WithMemTableSize(int64(settings.LogBytes)).
			// Badger limits a transaction to 15% of the memory table, and a value in the value log does not count.
			// With this limit, the largest batches of the cases fit.
			WithValueThreshold(int64(settings.PageBytes) / 4)
	}
	db, err := badger.Open(config)
	if err != nil {
		return nil, err
	}
	return &badgerEngine{db: db, path: path}, nil
}

func (engine *badgerEngine) Close() error { return engine.db.Close() }

func badgerGet(txn *badger.Txn, key []byte) ([]byte, error) {
	item, err := txn.Get(key)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return nil, ErrKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	// The empty slice keeps an empty value different from a missing key.
	return item.ValueCopy([]byte{})
}

func badgerGetAll(txn *badger.Txn, keys [][]byte) ([][]byte, error) {
	values := make([][]byte, len(keys))
	for i, key := range keys {
		value, err := badgerGet(txn, key)
		if err != nil && !errors.Is(err, ErrKeyNotFound) {
			return nil, err
		}
		values[i] = value
	}
	return values, nil
}

func (engine *badgerEngine) Get(key []byte) (value []byte, err error) {
	err = engine.db.View(func(txn *badger.Txn) error {
		value, err = badgerGet(txn, key)
		return err
	})
	return value, err
}

func (engine *badgerEngine) GetBatch(keys [][]byte) (values [][]byte, err error) {
	err = engine.db.View(func(txn *badger.Txn) error {
		values, err = badgerGetAll(txn, keys)
		return err
	})
	return values, err
}

// Transaction does the work again after a conflict with another transaction.
func (engine *badgerEngine) Transaction(keys [][]byte, pairs []Pair) (values [][]byte, err error) {
	for {
		err = engine.db.Update(func(txn *badger.Txn) error {
			if values, err = badgerGetAll(txn, keys); err != nil {
				return err
			}
			return badgerSetAll(txn, pairs)
		})
		if !errors.Is(err, badger.ErrConflict) {
			return values, err
		}
	}
}

func badgerSetAll(txn *badger.Txn, pairs []Pair) error {
	for _, pair := range pairs {
		if err := txn.Set(pair.Key, pair.Value); err != nil {
			return err
		}
	}
	return nil
}

// A transaction without reads has no conflicts.
func (engine *badgerEngine) Put(key, value []byte) error {
	return engine.db.Update(func(txn *badger.Txn) error { return txn.Set(key, value) })
}

func (engine *badgerEngine) PutBatch(pairs []Pair) error {
	return engine.db.Update(func(txn *badger.Txn) error { return badgerSetAll(txn, pairs) })
}

func (engine *badgerEngine) Delete(key []byte) error {
	return engine.db.Update(func(txn *badger.Txn) error { return txn.Delete(key) })
}

func (engine *badgerEngine) DeleteBatch(keys [][]byte) error {
	return engine.db.Update(func(txn *badger.Txn) error {
		for _, key := range keys {
			if err := txn.Delete(key); err != nil {
				return err
			}
		}
		return nil
	})
}

func (engine *badgerEngine) Sync() error { return engine.db.Sync() }

func (engine *badgerEngine) ScanPrefix(prefix []byte, visit func(key, value []byte) error) error {
	iteratorOptions := badger.DefaultIteratorOptions
	iteratorOptions.Prefix = prefix
	return engine.scan(iteratorOptions, prefix, nil, 0, visit)
}

func (engine *badgerEngine) ScanRange(start, end []byte, reverse bool, limit int, visit func(key, value []byte) error) error {
	iteratorOptions := badger.DefaultIteratorOptions
	iteratorOptions.Reverse = reverse
	if limit > 0 {
		iteratorOptions.PrefetchSize = min(limit, iteratorOptions.PrefetchSize)
	}
	if reverse {
		return engine.scan(iteratorOptions, nil, start, limit, visit)
	}
	return engine.scan(iteratorOptions, start, end, limit, visit)
}

// scan starts at the key first. bound is the end key, or the smallest key of a reverse scan.
func (engine *badgerEngine) scan(iteratorOptions badger.IteratorOptions, first, bound []byte, limit int, visit func(key, value []byte) error) error {
	return engine.db.View(func(txn *badger.Txn) error {
		iterator := txn.NewIterator(iteratorOptions)
		defer iterator.Close()
		visited := 0
		for iterator.Seek(first); iterator.Valid() && (limit == 0 || visited < limit); iterator.Next() {
			item := iterator.Item()
			if len(bound) > 0 {
				order := bytes.Compare(item.Key(), bound)
				if iteratorOptions.Reverse && order < 0 || !iteratorOptions.Reverse && order >= 0 {
					return nil
				}
			}
			if err := item.Value(func(value []byte) error { return visit(item.Key(), value) }); err != nil {
				return err
			}
			visited++
		}
		return nil
	})
}

func (engine *badgerEngine) StorageStats() (StorageStats, error) {
	return directoryStats(engine.path, ".mem")
}
