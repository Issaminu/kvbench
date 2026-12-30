// Package benchmarks embeds the JSON files that define every KVBench case.
// The files are the only definition of the workloads, for every engine and every language.
package benchmarks

import "embed"

// Files holds sizes.json and one file for each benchmark group.
//
//go:embed *.json
var Files embed.FS
