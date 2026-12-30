# Benchmark definitions

Each JSON file defines one group of cases. `kvbench` rejects an unknown field, an unknown case name, and a case that cannot give a known result.

```json
{
  "group": "point-read",
  "description": "One key per call.",
  "workload": "reads",
  "modes": ["durable"],
  "select": {"light": ["random/value=128/clients=1"]},
  "cases": [
    {
      "name": "random/value=${value}/clients=1",
      "matrix": {"value": [32, 128]},
      "load": {"records": "${records}", "value": "${value}"},
      "steps": [{"op": "get", "order": "random", "calls": "${reads}", "time": "main"}]
    }
  ]
}
```

## Group

| Field | Meaning |
| --- | --- |
| `group` | First part of each case name |
| `description` | Purpose of the group |
| `workload` | `reads`, `writes`, `deletes`, `mixed`, `lifecycle`, or `conformance`. The workload `writes` also selects `deletes` |
| `modes` | `durable`, `no-commit-sync`, or both. The default is both |
| `select` | Cases of a scale, or of the `focused` workload. A scale without a list has all cases |
| `cases` | List of cases |

## Case

| Field | Meaning |
| --- | --- |
| `name` | Name in the group |
| `description` | Purpose of the case, if the name does not show it |
| `matrix` | Lists of parameter values. Each combination makes one case. `${name}` gives the value. If the value is an object, `${name.field}` gives one field |
| `workload`, `modes` | Replace the values of the group |
| `keys` | `{"format": "text"}`, or `{"format": "binary", "size": 32768}`. The default is a binary key of 16 bytes |
| `load` | `records` and `value` (bytes). This data is in the database before the first step |
| `unit` | `pass` gives the time of the complete case. The default is the time of one call |
| `steps` | List of steps. The last step must leave the database open |

[sizes.json](sizes.json) gives the value of each size parameter, such as `${records}`, at each scale.

[settings.json](settings.json) gives the limits that every engine must use:

| Field | Meaning |
| --- | --- |
| `page_bytes` | Size of a page or a block of the main data structure |
| `cache_bytes` | Limit of a cache that the engine manages itself. It must hold the largest data set two times |
| `log_bytes` | Amount of new data that starts a move from the log to the main data structure |

## Step

| Field | Meaning |
| --- | --- |
| `op` | See below |
| `time` | `main` adds the step to `ns/op`. Another name makes the metric `<name>-ns`. A step without this field has no time |
| `latency` | `true` records the time of each call. It needs `"time": "main"` |
| `label` | Records the sizes after the step as `after-<label>-*`. It needs `"time": "main"` |
| `clients` | Number of threads. The default is 1 |
| `calls`, `keys` | Amount of work: a number of calls, or a number of keys. Use only one of them |
| `batch` | Keys in each call |
| `value` | Bytes in each new value |
| `records` | Number of records that the step selects from. The default is the loaded number |
| `space` | Key space. The loaded records are in space 1. Another space has new keys |
| `skip` | Start at this position in the order |
| `order` | See below |
| `miss_percent`, `miss` | Percentage of missing keys, and their position: `below`, `between`, `above`, or `any` |
| `then` | `get` or `sync` after each call. It is a part of that call |

| `op` | Work and additional fields |
| --- | --- |
| `open` | `mode` replaces the measured mode |
| `close`, `snapshot`, `crash` | A snapshot records the sizes. A crash kills the process |
| `warm-up` | Two updates of the first record. The first commit after an open can have a one-time cost |
| `get`, `put`, `delete` | One key for each call |
| `get-batch`, `put-batch`, `delete-batch` | `batch` keys for each call |
| `mixed` | `read_percent` of the calls are reads. The other calls are updates |
| `transaction` | `reads` and `writes` give the keys of each transaction |
| `scan-prefix` | `range_percent` or `prefix` |
| `scan-range` | `range_percent`, `limit`, and `reverse`. With `order`, each scan starts at a different key |
| `collection-create`, `collection-put-batch`, `collection-get` | `collections` and `depth` |
| `bucket-create`, `bucket-delete` | `collections` |

| `order` | Keys |
| --- | --- |
| `sequential` | Key order. This is the default |
| `random` | Each key one time, in a fixed random order. Then it starts again |
| `shuffled` | Key order between batches, and random order in each batch |
| `repeat` | Each batch has only 8 different keys |
| `alternating` | Each second key |
| `uniform` | Independent random keys. A key can occur more than one time |
| `hot` | 80% of the calls use 20% of the keys |

## Rules

- A write must change the value. An engine can skip a write that changes nothing.
- Two clients must not change the same key in one step. The final content would not be known.
- Put a `warm-up` step before a timed write.
- Read all data one time before a timed read. The first access to each page of a mapped file is slow.

After a change, run `go test ./...` and `go run ./cmd/kvbench check`.
