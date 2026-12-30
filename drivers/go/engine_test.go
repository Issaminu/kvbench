package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// kvbench check compares the results of every operation. These tests cover only what it cannot see.

var testSettings = Settings{PageBytes: 8192, CacheBytes: 1 << 20, LogBytes: 1 << 16}

func forEachEngine(t *testing.T, test func(t *testing.T, kind EngineKind, mode DurabilityMode, engine Engine)) {
	for _, kind := range engineKinds {
		for _, mode := range []DurabilityMode{DurabilityDurable, DurabilityNoCommitSync} {
			t.Run(string(kind)+"/"+string(mode), func(t *testing.T) {
				engine, err := openEngine(kind, t.TempDir(), mode, 1, testSettings)
				if err != nil {
					t.Fatal(err)
				}
				defer engine.Close()
				test(t, kind, mode, engine)
			})
		}
	}
}

func TestReadsReturnOwnedValues(t *testing.T) {
	forEachEngine(t, func(t *testing.T, _ EngineKind, _ DurabilityMode, engine Engine) {
		key, path := []byte("key"), [][]byte{[]byte("collection")}
		if err := engine.Put(key, []byte("value")); err != nil {
			t.Fatal(err)
		}
		single := func(value []byte, err error) ([][]byte, error) { return [][]byte{value}, err }
		reads := map[string]func() ([][]byte, error){
			"get":       func() ([][]byte, error) { return single(engine.Get(key)) },
			"get-batch": func() ([][]byte, error) { return engine.(BatchReader).GetBatch([][]byte{key, key}) },
		}
		if transactor, ok := engine.(Transactor); ok {
			reads["transaction"] = func() ([][]byte, error) { return transactor.Transaction([][]byte{key, key}, nil) }
		}
		if collections, ok := engine.(CollectionEngine); ok {
			if err := errors.Join(collections.CreateCollection(path), collections.PutCollectionBatch(path, []Pair{{Key: key, Value: []byte("value")}})); err != nil {
				t.Fatal(err)
			}
			reads["collection-get"] = func() ([][]byte, error) { return single(collections.GetCollection(path, key)) }
		}
		for name, read := range reads {
			// A changed result must not change the other results or the stored value.
			for range 2 {
				values, err := read()
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				for _, value := range values {
					if string(value) != "value" {
						t.Fatalf("%s returned %q", name, value)
					}
					value[0] = 'x'
				}
			}
		}
	})
}

func TestWritesDoNotKeepTheirArguments(t *testing.T) {
	forEachEngine(t, func(t *testing.T, _ EngineKind, _ DurabilityMode, engine Engine) {
		pair := func(key string) Pair { return Pair{Key: []byte(key), Value: []byte("value")} }
		writes := map[string]func(Pair) error{
			"put":       func(p Pair) error { return engine.Put(p.Key, p.Value) },
			"put-batch": func(p Pair) error { return engine.(BatchWriter).PutBatch([]Pair{p}) },
		}
		if transactor, ok := engine.(Transactor); ok {
			writes["transaction"] = func(p Pair) error { _, err := transactor.Transaction(nil, []Pair{p}); return err }
		}
		for key, write := range writes {
			p := pair(key)
			if err := write(p); err != nil {
				t.Fatal(err)
			}
			p.Key[0], p.Value[0] = 'x', 'x'
			if value, err := engine.Get([]byte(key)); err != nil || string(value) != "value" {
				t.Fatalf("%s kept its arguments: %q, %v", key, value, err)
			}
		}
	})
}

func TestScansReturnTheErrorOfTheVisitor(t *testing.T) {
	stop := errors.New("stop")
	visit := func(_, _ []byte) error { return stop }
	forEachEngine(t, func(t *testing.T, _ EngineKind, _ DurabilityMode, engine Engine) {
		if err := engine.Put([]byte("key"), []byte("value")); err != nil {
			t.Fatal(err)
		}
		for name, err := range map[string]error{
			"prefix":  engine.(PrefixScanner).ScanPrefix(nil, visit),
			"range":   engine.(RangeScanner).ScanRange(nil, nil, false, 0, visit),
			"reverse": engine.(RangeScanner).ScanRange(nil, nil, true, 0, visit),
			"limit":   engine.(RangeScanner).ScanRange(nil, nil, false, 1, visit),
		} {
			if !errors.Is(err, stop) {
				t.Errorf("%s scan returned %v", name, err)
			}
		}
	})
}

func TestSupportedOperations(t *testing.T) {
	// This engine hides all optional methods.
	if got := supportedOperations(struct{ Engine }{}); !slices.Equal(got, []string{"get", "put"}) {
		t.Fatalf("a minimal engine supports %q", got)
	}
	want := map[EngineKind]int{EngineKVLite: 16, EngineBBolt: 16, EnginePebble: 9, EngineBadger: 10}
	forEachEngine(t, func(t *testing.T, kind EngineKind, _ DurabilityMode, engine Engine) {
		if got := supportedOperations(engine); len(got) != want[kind] {
			t.Fatalf("the engine supports %d operations, want %d: %q", len(got), want[kind], got)
		}
	})
}

// A reopen that writes would add work to the timed open of a case.
func TestReopenDoesNotChangeTheFile(t *testing.T) {
	forEachEngine(t, func(t *testing.T, kind EngineKind, mode DurabilityMode, _ Engine) {
		if kind != EngineKVLite && kind != EngineBBolt {
			t.Skip("an LSM engine makes a new log at each open")
		}
		dataDir := t.TempDir()
		var files [2][]byte
		for i := range files {
			engine, err := openEngine(kind, dataDir, mode, 1, testSettings)
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				err = engine.Put([]byte("key"), []byte("value"))
			}
			if err := errors.Join(err, engine.Close()); err != nil {
				t.Fatal(err)
			}
			if files[i], err = os.ReadFile(filepath.Join(dataDir, string(kind)+".db")); err != nil {
				t.Fatal(err)
			}
		}
		if !bytes.Equal(files[0], files[1]) {
			t.Fatal("the reopen changed the database file")
		}
	})
}

func TestBBoltUsesBatchOnlyForConcurrentDurableWrites(t *testing.T) {
	for _, clients := range []int{1, 8} {
		for _, mode := range []DurabilityMode{DurabilityDurable, DurabilityNoCommitSync} {
			t.Run(fmt.Sprintf("%s/clients=%d", mode, clients), func(t *testing.T) {
				engine, err := openEngine(EngineBBolt, t.TempDir(), mode, clients, testSettings)
				if err != nil {
					t.Fatal(err)
				}
				defer engine.Close()
				if got, want := engine.(*bboltEngine).useWriteBatch, mode == DurabilityDurable && clients > 1; got != want {
					t.Fatalf("batch use is %t, want %t", got, want)
				}
			})
		}
	}
}

func TestValidateFindsChangedSettings(t *testing.T) {
	engine, err := openEngine(EngineBBolt, t.TempDir(), DurabilityDurable, 1, testSettings)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	engine.(*bboltEngine).db.NoSync = true
	if err := engine.(Validator).Validate(); err == nil {
		t.Fatal("accepted a changed setting")
	}
}

// The test values are not defaults, so a setting that is not applied gives an error.
func TestEnginesUseTheSettings(t *testing.T) {
	forEachEngine(t, func(t *testing.T, kind EngineKind, _ DurabilityMode, engine Engine) {
		switch kind {
		case EngineKVLite:
			stats, err := engine.(*kvliteEngine).db.Stats()
			if err != nil || stats.CheckpointThresholdBytes != uint64(testSettings.LogBytes) {
				t.Fatalf("the checkpoint threshold is %d with error %v", stats.CheckpointThresholdBytes, err)
			}
		case EngineBBolt:
			if size := engine.(*bboltEngine).db.Info().PageSize; size != testSettings.PageBytes {
				t.Fatalf("the page size is %d", size)
			}
		case EngineBadger:
			options := engine.(*badgerEngine).db.Opts()
			if options.BlockSize != testSettings.PageBytes || options.BlockCacheSize != int64(testSettings.CacheBytes) || options.MemTableSize != int64(testSettings.LogBytes) {
				t.Fatalf("the settings are %+v", options)
			}
		}
	})
}
