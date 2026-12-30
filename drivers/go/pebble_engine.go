package main

import (
	"bytes"
	"errors"
	"slices"

	"github.com/cockroachdb/pebble/v2"
	"github.com/cockroachdb/pebble/v2/bloom"
	"github.com/cockroachdb/pebble/v2/sstable"
)

// pebbleEngine has no transactions and no collections, because Pebble does not have them.
type pebbleEngine struct {
	db    *pebble.DB
	path  string
	write *pebble.WriteOptions
}

type quietPebbleLogger struct{ pebble.Logger }

func (quietPebbleLogger) Infof(string, ...any)  {}
func (quietPebbleLogger) Errorf(string, ...any) {}

func openPebbleEngine(path string, mode DurabilityMode, settings Settings) (Engine, error) {
	engine := &pebbleEngine{path: path, write: pebble.Sync}
	if mode == DurabilityNoCommitSync {
		engine.write = pebble.NoSync
	}
	options := &pebble.Options{
		FormatMajorVersion: pebble.FormatNewest,
		Logger:             quietPebbleLogger{pebble.DefaultLogger},
		MemTableSize:       uint64(settings.LogBytes),
	}
	if settings.CacheBytes > 0 {
		options.Cache = pebble.NewCache(int64(settings.CacheBytes))
		// The database keeps its own reference.
		defer options.Cache.Unref()
	}
	for i := range options.Levels {
		options.Levels[i].BlockSize = settings.PageBytes
		options.Levels[i].FilterPolicy = bloom.FilterPolicy(filterBitsPerKey)
		options.Levels[i].Compression = func() *sstable.CompressionProfile { return sstable.NoCompression }
	}
	var err error
	engine.db, err = pebble.Open(path, options)
	return engine, err
}

func (engine *pebbleEngine) Close() error { return engine.db.Close() }

func pebbleGet(reader pebble.Reader, key []byte) ([]byte, error) {
	value, closer, err := reader.Get(key)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, ErrKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	return append([]byte{}, value...), closer.Close()
}

func (engine *pebbleEngine) Get(key []byte) ([]byte, error) { return pebbleGet(engine.db, key) }

func (engine *pebbleEngine) GetBatch(keys [][]byte) ([][]byte, error) {
	snapshot := engine.db.NewSnapshot()
	values := make([][]byte, len(keys))
	for i, key := range keys {
		value, err := pebbleGet(snapshot, key)
		if err != nil && !errors.Is(err, ErrKeyNotFound) {
			return nil, errors.Join(err, snapshot.Close())
		}
		values[i] = value
	}
	return values, snapshot.Close()
}

func (engine *pebbleEngine) Put(key, value []byte) error {
	return engine.db.Set(key, value, engine.write)
}

func (engine *pebbleEngine) PutBatch(pairs []Pair) error {
	batch := engine.db.NewBatch()
	for _, pair := range pairs {
		if err := batch.Set(pair.Key, pair.Value, nil); err != nil {
			return errors.Join(err, batch.Close())
		}
	}
	return errors.Join(batch.Commit(engine.write), batch.Close())
}

func (engine *pebbleEngine) Delete(key []byte) error { return engine.db.Delete(key, engine.write) }

func (engine *pebbleEngine) DeleteBatch(keys [][]byte) error {
	batch := engine.db.NewBatch()
	for _, key := range keys {
		if err := batch.Delete(key, nil); err != nil {
			return errors.Join(err, batch.Close())
		}
	}
	return errors.Join(batch.Commit(engine.write), batch.Close())
}

// Sync writes an empty log record in durable mode. This also makes all earlier commits durable.
func (engine *pebbleEngine) Sync() error { return engine.db.LogData(nil, pebble.Sync) }

func (engine *pebbleEngine) ScanPrefix(prefix []byte, visit func(key, value []byte) error) error {
	return engine.scan(prefix, prefixEnd(prefix), false, 0, visit)
}

func (engine *pebbleEngine) ScanRange(start, end []byte, reverse bool, limit int, visit func(key, value []byte) error) error {
	return engine.scan(start, end, reverse, limit, visit)
}

func (engine *pebbleEngine) scan(start, end []byte, reverse bool, limit int, visit func(key, value []byte) error) error {
	options := &pebble.IterOptions{}
	// A bound of length zero is not the same as no bound.
	if len(start) > 0 {
		options.LowerBound = start
	}
	if len(end) > 0 {
		options.UpperBound = end
	}
	iterator, err := engine.db.NewIter(options)
	if err != nil {
		return err
	}
	first, next := iterator.First, iterator.Next
	if reverse {
		first, next = iterator.Last, iterator.Prev
	}
	for valid, visited := first(), 0; valid && (limit == 0 || visited < limit); valid, visited = next(), visited+1 {
		value, err := iterator.ValueAndErr()
		if err == nil {
			err = visit(iterator.Key(), value)
		}
		if err != nil {
			return errors.Join(err, iterator.Close())
		}
	}
	return iterator.Close()
}

// prefixEnd returns the first key after all keys with prefix, or nil if there is no such key.
func prefixEnd(prefix []byte) []byte {
	end := bytes.TrimRight(prefix, "\xff")
	if len(end) == 0 {
		return nil
	}
	end = slices.Clone(end)
	end[len(end)-1]++
	return end
}

func (engine *pebbleEngine) StorageStats() (StorageStats, error) {
	return directoryStats(engine.path, ".log")
}
