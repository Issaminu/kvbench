# KVBench

[![MIT License](https://img.shields.io/badge/license-MIT-green)](LICENSE)

KVBench compares embedded key/value databases. JSON files define every benchmark one time. A small driver for each language runs the same calls on its databases, so each database runs in its own language.

| Driver | Engines |
| --- | --- |
| [Go](drivers/go) | [`kvlite`](https://github.com/Issaminu/kvlite), [`bbolt`](https://github.com/etcd-io/bbolt), [`pebble`](https://github.com/cockroachdb/pebble), [`badger`](https://github.com/dgraph-io/badger) |
| [C](drivers/c) | [`lmdb`](https://github.com/LMDB/lmdb), [`libmdbx`](https://github.com/erthink/libmdbx), [`sqlite`](https://sqlite.org) |
| [C++](drivers/cpp) | [`rocksdb`](https://github.com/meta/rocksdb) |
| [Rust](drivers/rust) | [`redb`](https://github.com/cberner/redb), [`fjall`](https://github.com/fjall-rs/fjall) |
| [Java](drivers/java) | [`h2-mvstore`](https://h2database.com/html/mvstore.html) |

```text
benchmarks/*.json  ->  kvbench  ->  plan file  ->  driver (one new process)  ->  raw measurements  ->  report
```

| Part | Contents |
| --- | --- |
| [benchmarks/](benchmarks/README.md) | The benchmark definitions |
| [cmd/kvbench](cmd/kvbench), [internal/](internal) | The tool: it makes the plans, starts the drivers, calculates the metrics, and writes the report |
| [drivers/](drivers) | One directory for each language |
| [run-verdict.sh](run-verdict.sh), [verdict/](verdict) | Run the tool on Verdict |
| [docs/driver-protocol.md](docs/driver-protocol.md) | The rules of a driver |

A plan file has the exact keys, values, calls, and expected results of one case. Thus a driver has no benchmark logic, and each language does the same work.

## Run

The tool needs Go 1.26 and the compiler of each driver that you select: a C and C++ compiler with `make`, Rust 1.95 or later, or Java 21 or later. The first build of `rocksdb` takes some minutes. `~/.cache/kvbench` keeps the result.

```sh
go run ./cmd/kvbench list -scale medium                      # Print the cases.
go run ./cmd/kvbench check                                   # Check the results of every case. This command measures nothing.
go run ./cmd/kvbench check -engines kvlite,lmdb,redb
go run ./cmd/kvbench run -engines kvlite,bbolt -workloads reads
go run ./cmd/kvbench run -case point-read/random/value=128/clients=1 -mode durable
```

The Go driver uses the KVLite release in [drivers/go/go.mod](drivers/go/go.mod). To measure a KVLite checkout with its uncommitted changes, make a `go.work` file above both repositories:

```sh
go work init ./kvlite ./kvbench ./kvbench/drivers/go
```

Run `check` before a measurement. For results that you compare or publish, use a machine without other work, or Verdict.

### Run on Verdict

[Verdict](https://verdict.build) runs a command in rounds on dedicated processor cores (Linux, x86-64). `run-verdict.sh` runs KVBench there with fixed compiler versions. It uses the KVLite checkout in `../kvlite`, or in `KVLITE_DIR`. It uploads the KVLite and KVBench files, with uncommitted changes, but without the files that Git ignores.

```sh
./run-verdict.sh engines -scale test -- --local --rounds 1            # Test the commands on this machine: no upload, no cost.
./run-verdict.sh engines -scale light -- --rounds 1 --max-usd 2       # Find the time and the cost of one round.
./run-verdict.sh engines -scale large                                 # Measure all engines.
./run-verdict.sh compare main -scale light                            # Compare the KVLite working tree with main.
./run-verdict.sh import RUN_ID                                        # Write the usual report from the log of a run.
```

- `engines` runs the same code on both sides, so 5 rounds give 10 samples of each case. The import puts both sides in one report.
- `compare` runs only `kvlite`, if `-engines` does not select more. Read the result of each case. The total time of Verdict also has the load of the data and the start of each process. The import writes one report for each side.
- The build runs one round before the measurement. A wrong result stops the run.
- A run has no spending limit without `--max-usd`.
- The disk of Verdict is usually faster than a normal SSD, so do not compare its durable times with another machine.

### Options

| Option | Purpose |
| --- | --- |
| `-scale` | `light`, `medium`, or `large`. `check` uses `test` by default |
| `-workloads` | `focused`, `reads`, `writes`, `deletes`, `mixed`, or `all` |
| `-case`, `-mode` | One exact case name, and one durability mode |
| `-engines` | Engines, separated by commas |
| `-rounds`, `-warmup-rounds` | Measured rounds (6 at light, 10 at medium, 15 at large) and rounds before the measurement (1) |
| `-profile-engines`, `-profile-repeats` | Engines to profile after the measurement, and the runs of each case (5) |
| `-baseline` | Engine that the report compares with the others (`kvlite`, or the first engine if `kvlite` is not selected) |
| `-launcher` | Program that starts each driver process |

## Method

- Each sample runs in a new process with a new database. No sample sees the heap or the files of another sample.
- The engines of one case run one after the other. The first engine changes in each round, and the durability mode order changes too.
- The amount of work is fixed. All engines receive the same calls in the same order.
- The timer covers the database calls only. It does not include the load, the result checks, or the start of the process. Lifecycle cases measure open and close.
- The driver loads the data in durable mode, and then opens the database again in the measured mode.
- After each case, the driver compares the complete database with the expected content. A wrong result stops the run.
- Read cases read all data one time before the timer starts, so they do not measure the first access to a page.
- A recovery case kills the process. It does not test a power failure.

### Durability modes

| Engine | `durable` | `no-commit-sync` |
| --- | --- | --- |
| `kvlite` | `SyncFull` | `SyncNone` |
| `bbolt` | `NoSync=false`, `NoGrowSync=false` | `NoSync=true`, `NoGrowSync=true` |
| `lmdb` | Default synchronized commits | `MDB_NOSYNC` and `MDB_WRITEMAP` |
| `libmdbx` | `MDBX_SYNC_DURABLE` | `MDBX_UTTERLY_NOSYNC` and `MDBX_WRITEMAP` |
| `pebble` | `pebble.Sync` | `pebble.NoSync` |
| `badger` | `SyncWrites=true` | `SyncWrites=false` |
| `sqlite` | WAL mode, `synchronous=FULL` | WAL mode, `synchronous=OFF` |
| `rocksdb` | `WriteOptions::sync=true` | `WriteOptions::sync=false` |
| `redb` | `Durability::Immediate` | `Durability::None` |
| `fjall` | `PersistMode::SyncData` for each commit | `PersistMode::Buffer` |
| `h2-mvstore` | `commit` and `sync` for each write | `commit` for each write |

A durable write returns after the storage sync. A write in the `no-commit-sync` mode does not wait, and a power failure can lose it or damage the database.

### Common settings

[benchmarks/settings.json](benchmarks/settings.json) has the limits of every engine. Each driver applies them at each open, in place of the defaults of the engine.

| Engine | `page_bytes`: 4 KiB | `cache_bytes`: 256 MiB | `log_bytes`: 8 MiB |
| --- | --- | --- | --- |
| `kvlite` | Page of the operating system | Kernel page cache | `CheckpointThresholdBytes` |
| `bbolt`, `lmdb`, `libmdbx` | Page size | Kernel page cache | No log |
| `sqlite` | `page_size` | `cache_size`, divided by the number of clients | `wal_autocheckpoint` |
| `redb` | Always 4 KiB | Cache size | No log |
| `h2-mvstore` | `pageSplitSize` | `cacheSize` | No log |
| `pebble`, `badger`, `rocksdb`, `fjall` | Block size | Block cache size | Memory table size |

- **Cache:** the largest loaded data set has 64 MiB, so all data fits in the cache of every engine. A test checks this. An engine that maps its file has no cache limit of its own.
- **Log:** an engine with a log starts to move new data to its main structure after this amount.
- **Compression:** off for every engine that has it.
- **Checksums of data pages:** off where the engine permits it. pebble, badger, redb, fjall, and h2-mvstore always calculate them.
- **Bloom filters:** about 10 bits for each key in every LSM engine.
- **Processors:** all engines can use the same processors.
- `kvlite` has no option for its page size. The page size is 4 KiB on most Linux machines and 16 KiB on a Mac with an Apple processor. `kvbench run` prints a warning if it is different.

### Differences between the engines

| Engine | Structure | Reads | Writes | Collection |
| --- | --- | --- | --- | --- |
| `kvlite` | B+tree with a log | `Get`, `GetBatch` | `Put`, `Delete`, and their batch methods | Nested bucket |
| `bbolt` | Copy-on-write B+tree | One read transaction | `Update`, or `Batch` for concurrent durable calls | Nested bucket |
| `lmdb`, `libmdbx` | Copy-on-write B+tree | One read transaction for each thread, with a renew for each call | One write transaction, with a cursor for a batch | Flat named database |
| `sqlite` | B-tree with a log | Prepared `SELECT`, one connection for each thread | Prepared `INSERT OR REPLACE` or `DELETE` | Table `WITHOUT ROWID` |
| `redb` | Copy-on-write B+tree | One read transaction | One write transaction | Flat table |
| `h2-mvstore` | Log-structured B-tree | `MVMap.get` | Map calls and one commit, with one writer lock | Map |
| `pebble` | LSM tree with a log | `Get`, or one snapshot for a batch | `Set`, `Delete`, or one batch | Not supported |
| `badger` | LSM tree with a value log | One read transaction | One write transaction | Not supported |
| `rocksdb` | LSM tree with a log | `Get`, `MultiGet` | `Put`, `Delete`, or one batch | Column family |
| `fjall` | LSM tree with a log | `get`, or one snapshot for a batch | `insert`, `remove`, or one atomic batch | Flat keyspace |

- Each read returns a value that stays valid after the call. The Go engines return a new value. The C, C++, and Rust drivers copy borrowed values to a buffer that they use again. fjall returns a value with a reference count, and h2-mvstore returns its cached object. Scans use borrowed values.
- KVLite groups concurrent durable writes. The bbolt batch size is the number of clients, and its longest delay is 100 microseconds.
- A result includes the language of the engine: the garbage collector is a part of the times of the Go and Java engines. No engine runs through a binding to another language.
- An engine with its own cache can keep data there and also in the kernel page cache, so compare the memory metrics too.
- The LSM engines merge their files in background threads. This work can continue after the timer stops.
- fjall and rocksdb create a collection first, and then write its entries in one batch. The other engines use one commit.
- sqlite results include the SQL layer. Its table keeps the values in the B-tree of the key, and this is slow for large values.
- sqlite and h2-mvstore permit one writer, so their drivers use a lock for concurrent writes.
- h2-mvstore shows each change to other threads immediately, so a concurrent read can see a part of a batch.
- pebble has no transactions. rocksdb uses an optimistic transaction, and only for the transaction cases.
- badger stores a value of 1 KiB or more in its value log. Without this, the largest batches do not fit in one transaction.
- The Java driver replays each plan on a copy of the data for at least one second before the measurement. Thus it measures compiled code. Its peak memory includes this work.
- KVLite moves its log to the database file during close, so `lifecycle/close-after-writes` includes more work than a bbolt close.
- The key limit is 511 bytes for LMDB and 2,022 bytes for libmdbx, so they do not run the case with 32 KiB keys.
- A dash (`—`) in the results shows that an engine does not support a case. The report gives the reason. A driver never imitates a missing operation.

## Results

| File | Contents |
| --- | --- |
| `report.md`, `report.json` | The report, for people and for programs |
| `results.csv` | One table with every metric of every case, and one column for each engine. A dash shows a case that is not supported, and an empty value shows a metric that the engine does not have |
| `summary.csv`, `metrics.csv`, `comparisons.csv` | Times, all metrics, and comparisons with the baseline |
| `run.json`, `samples.jsonl` | Settings of the run, and the metrics of each sample |
| `verdict.json`, `build.log` | Processor, commits, compiler versions, and the result of Verdict (`run-verdict.sh import` only) |
| `profiles/` | Profiles, traces, and driver programs |

`kvbench report -results DIR` writes the report again from `run.json` and `samples.jsonl`. Add `-baseline ENGINE` to compare with another engine. It does not measure again. If a run stopped early, the report uses its complete rounds.

A run never writes to a directory that has the results of another run.

| Metric | Meaning |
| --- | --- |
| `ns/op` | Time of one database call. In a lifecycle case, the time of one complete pass |
| `keys/s` | Keys that the calls read, write, or delete in one second |
| `p50-ns`, `p95-ns`, `p99-ns`, `max-ns` | Time of single calls in the latency cases. A prefix such as `get-` selects one type of call |
| `close-ns`, `reopen-ns` | Time of an additional timer |
| `process-peak-memory-B` | Largest resident memory of the driver process, on Linux only. It includes the load, the plan, the language runtime, and the resident pages of mapped files |
| `go-alloc-B/op`, `go-allocs/op` | Go memory allocation. Go engines only |
| `write-calls/op`, `storage-written-B/op` | Linux write counters of the process. They do not include all writes through a memory map |
| `wal-B/op`, `wal-commits/op`, `checkpoints/op` | KVLite counters |
| `primary-B`, `log-B`, `persistent-B`, `os-allocated-B` | Database size, log size, their sum, and allocated disk space |

A size has a prefix for its moment: `loaded-`, `peak-`, `final-`, or `after-<label>-`.

The report compares the median times. Two engines have a clear difference only when their ranges do not overlap. A clear difference on one machine is not a proof for other machines. Compare two runs only when the scale, storage, processors, and machine are the same.

Profiles come from separate runs after the measurement. Only the Go driver can record them now. They include the result checks and the profiler cost, so do not use them as times.

## Add a benchmark, an engine, or a language

- **Benchmark:** add a case to a file in `benchmarks/`. No driver changes.
- **Engine:** add it to the driver of its language and to `driver.json`. A C or C++ engine is a table of functions ([engine.h](drivers/c/src/engine.h)), a Rust engine is a trait ([engine.rs](drivers/rust/src/engine.rs)), and a Java engine is an interface ([Engine.java](drivers/java/src/Engine.java)).
- **Language:** add `drivers/<language>/` with a `driver.json` file and a program that follows the [driver protocol](docs/driver-protocol.md). `kvbench check` tests it.

## Development

The tool and each driver are separate programs:

```sh
go vet ./... && go test ./...
(cd drivers/go && go vet ./... && go test ./...)
(cd drivers/rust && cargo fmt --check && cargo clippy -- -D warnings)
KVBENCH_CFLAGS=-fsanitize=address,undefined go run ./cmd/kvbench check -engines lmdb,libmdbx,sqlite
go run ./cmd/kvbench check
```

## License

KVBench is available under the [MIT License](LICENSE).
