# Driver protocol

A driver is a program that replays a plan file on one engine and writes raw measurements. It does not read JSON definitions, make keys, or calculate metrics. The drivers in [drivers](../drivers) are examples.

## driver.json

`kvbench` finds each `drivers/*/driver.json` file:

```json
{
  "name": "go",
  "build": ["go", "build", "-o", "{output}", "."],
  "engines": ["kvlite", "badger"],
  "not_supported": {"badger": ["bucket-create", "bucket-delete"]}
}
```

`not_supported` lists the operations that an engine does not have. The cases that need them get a dash in the results. The build fails if this list and `--describe` do not agree. Thus a driver cannot lose an operation by mistake.

`build` runs in the directory of the driver. `{output}` is the path of the program to make. The source directory can be read-only, so a build writes all other files to a cache: the cache of its language, or `KVBENCH_CACHE` (default: `~/.cache/kvbench`). Use fixed versions of the databases. An engine name must be different from all engine names in the other drivers.

## Command line

`driver --describe` prints one JSON object:

```json
{
  "runtime": "rustc 1.100.1",
  "profiles": false,
  "engines": [{"name": "redb", "version": "5.0.1", "operations": ["get", "put"], "max_key_bytes": 65535}]
}
```

- `engines` has the same names and order as `driver.json`.
- `operations` lists the supported operations of the table below. `kvbench` does not run a case that needs another operation.
- `max_key_bytes` is the limit of the engine, if it has one.
- `profiles` tells if the driver can record profiles. See [Profiles](#profiles).

To replay a plan:

```text
driver --engine NAME --plan FILE --data DIR --result FILE --latencies FILE --page-bytes N --cache-bytes N --log-bytes N [--profile DIR]
```

- `--data` is a directory for the database files. After a crash step, the next process uses the same directory.
- `--page-bytes`, `--cache-bytes`, and `--log-bytes` are the common settings of [settings.json](../benchmarks/settings.json). The driver must apply each one that the engine has, and it must not use the default of the engine. An engine without its own cache or without a log ignores that setting. Switch off compression and optional checksums of data pages.
- `--profile` occurs only for a driver with `"profiles": true`. The driver writes its profiles to this directory.
- For an error, the driver writes a message to standard error and exits with a code that is not 0.

## Plan file

All numbers are little-endian. The file starts with a header of 72 bytes: the 8 bytes `KVBPLAN\x01`, and then 8 `u64` numbers. These numbers are the byte offset and the count of the steps, the operations, the items, and the blob. The count of the blob is its size in bytes.

**Step, 40 bytes**

| Offset | Type | Field | Meaning |
| ---: | --- | --- | --- |
| 0 | u32 | kind | See below |
| 4 | u32 | mode | For open: 1 is durable, 2 is no-commit-sync |
| 8 | u32 | clients | For run: the number of threads. For open: the largest number of threads in the plan |
| 12 | u32 | flags | 1: timed. 2: record the time of each call. 4: the checksum is valid |
| 16 | u32 | first | First operation of a run step, or first item of a verify step |
| 20 | u32 | count | Number of operations or items |
| 24 | u64 | entries | Number of entries that the calls must return |
| 32 | u64 | checksum | Sum of the digests that the calls must return |

**Operation, 32 bytes**

| Offset | Type | Field | Meaning |
| ---: | --- | --- | --- |
| 0 | u32 | kind | See below |
| 4 | u32 | first_item | First item of the operation |
| 8 | u32 | path_items | Items of the collection path. They come first |
| 12 | u32 | read_items | Items to read or delete. They come second |
| 16 | u32 | write_items | Items to write. They come last |
| 20 | u32 | limit | Largest number of entries of a scan. 0 is no limit |
| 24 | u32 | flags | 1: scan from the last key to the first key |
| 28 | u32 | reserved | 0 |

**Item, 24 bytes**

| Offset | Type | Field |
| ---: | --- | --- |
| 0 | u64 | key offset in the blob |
| 8 | u64 | value offset in the blob |
| 16 | u32 | key length |
| 20 | u32 | value length. `0xFFFFFFFF` is no value |

## Steps

| Kind | Step | Work |
| ---: | --- | --- |
| 1 | open | Open the database in the given mode. Create it if it does not exist |
| 2 | close | Close the database |
| 3 | run | Make the calls, and check `entries` and `checksum` |
| 4 | verify | Compare the complete main collection with the items. The items are in key order |
| 5 | snapshot | Record the sizes. This step has no time |
| 6 | crash | Kill this process with SIGKILL |

At the end of the plan, the driver closes the database.

In a run step with `n` clients, client `c` makes the calls from `count*c/n` up to, but not including, `count*(c+1)/n`. The threads exist before the timer starts, and they start together.

## Operations

| Kind | Operation | Items | Result |
| ---: | --- | --- | --- |
| 1 | get | 1 read | An entry, or a miss |
| 2 | put | 1 write | |
| 3 | delete | 1 read | A missing key is not an error |
| 4 | get-batch | n reads | An entry or a miss for each key, from one snapshot |
| 5 | put-batch | n writes | One atomic commit |
| 6 | delete-batch | n reads | One atomic commit |
| 7 | transaction | n reads, n writes | Do the reads and then the writes in one write transaction |
| 8 | scan-prefix | 1 read: the key is the prefix | Each entry with that prefix |
| 9 | scan-range | 1 read: the key is the first key, and the value is the end key | Each entry in the range, up to `limit` |
| 10 | sync | | Sync all earlier commits to the storage |
| 11 | collection-create | path | |
| 12 | collection-put-batch | path, n writes | One atomic commit |
| 13 | collection-get | path, 1 read | An entry, or a miss |
| 14 | bucket-create | path, n writes | Create a bucket with these entries |
| 15 | bucket-delete | path | Delete the complete bucket |
| 16 | bucket-exists | path | Add 1 to `entries` if the bucket exists |

- A range does not include the end key. An empty first key means the start of the collection, and an item without a value means no end key. A reverse scan starts at the last key and never has an end key.
- Each value of a get, a batch get, and a transaction must be a complete copy that belongs to the caller. If the engine returns borrowed memory, a cached object, or a value with a reference count, the driver copies the value. It can use the same buffer again for the next call. Make sure that the compiler cannot remove the copy.
- The caller can change its keys and values after a write returns. If the engine keeps them, the driver copies them first.
- A scan can use borrowed values.
- Use the fastest correct API of the engine. Do not use one operation to imitate another. Leave it out of `operations`.

## Digest

The driver adds the digest of each result to a `u64` sum. Overflow wraps.

```text
PRIME = 1099511628211
digest = key_length * PRIME
if key_length > 0:
    digest = (digest ^ first_key_byte) * PRIME
    digest = (digest ^ last_key_byte) * PRIME
if the key exists:
    digest = (digest ^ (value_length + 1)) * PRIME
    if value_length > 0:
        digest = (digest ^ first_value_byte) * PRIME
        digest = (digest ^ last_value_byte) * PRIME
```

## Timing

A language with a compiler that works at run time must first replay the plan on a copy of the data directory. Otherwise the first calls measure slow code.

For a timed step:

1. Prepare all arguments of the calls. This includes a collection handle, if a program with this engine keeps such a handle.
2. Record the `before` counters and sizes.
3. Read a monotonic clock, do the work, and read the clock again.
4. Record the `after` counters and sizes.
5. Check the results.

The loop adds the digest in the timed work, so the compiler cannot remove a read. All other checks are out of the timed work.

## Results

The result file has one object for each timed step and each snapshot step, in plan order. `step` is the index of the step in the plan.

```json
{
  "steps": [
    {
      "step": 4,
      "nanoseconds": 81234567,
      "before": {"counters": {"write-calls": 10}, "gauges": {"primary-B": 4096, "log-B": 0}},
      "after": {"counters": {"write-calls": 12}, "gauges": {"primary-B": 8192, "log-B": 0}}
    }
  ],
  "peak_memory_bytes": 25165824
}
```

- A counter only increases. The report shows its change for each call.
- A gauge is a current value. `primary-B`, `log-B`, and `os-allocated-B` have the same meaning in all drivers. Leave out a value that is not known. A file with holes counts only its allocated part.
- A snapshot step has only `after`.
- `peak_memory_bytes` is the largest resident memory of the process at the end of the last timed step. On Linux, read `VmHWM` in `/proc/self/status` before the `after` values and the checks. Do not use `getrusage`: its value can include the memory of `kvbench`. Leave the field out if the value is not known.

The latencies file has one `u64` time in nanoseconds for each operation of the step with flag 2. The driver writes this file only when the plan has such a step.

## Profiles

A driver can use any profiler, for example `pprof` for Go or Linux `perf` for C and Rust. `kvbench` never reads the profile files. The CPU profile must start at the first timed step.

`kvbench` runs the case some times with `--profile DIR/1`, `--profile DIR/2`, and so on. Then it runs:

```text
driver --engine NAME --summarize-profiles DIR
```

The driver merges the profiles and writes `DIR/summary.json`. It can write other files there too.

```json
{
  "cpu_ms": 1250,
  "cpu_self": [{"function": "mdb_page_search", "per_run": "80ms", "percent": "32.00%"}],
  "cpu_total": [],
  "alloc_self": [],
  "alloc_total": []
}
```

- `cpu_ms` is the sampled CPU time of all runs.
- Each list has at most three functions, with the largest first. `self` has the cost of the function only, and `total` includes the functions that it calls.
- `cpu_self`, `cpu_total`, and `alloc_total` have only functions of the engine.
- The two `alloc` lists are optional.

## Test a driver

`kvbench check -engines NAME` runs every case at the smallest scale and compares all results.
