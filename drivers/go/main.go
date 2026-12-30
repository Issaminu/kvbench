// Command go is the KVBench driver for engines with a Go API.
//
// It replays a plan file on one engine and writes raw measurements. docs/driver-protocol.md defines the protocol.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("driver", flag.ContinueOnError)
	describeEngines := flags.Bool("describe", false, "print the engines of this driver as JSON")
	engine := flags.String("engine", "", "engine name")
	planPath := flags.String("plan", "", "plan file")
	dataDir := flags.String("data", "", "directory of the database files")
	resultPath := flags.String("result", "", "file for the measurements")
	latencyPath := flags.String("latencies", "", "file for the time of each call")
	var settings Settings
	flags.IntVar(&settings.PageBytes, "page-bytes", 0, "size of a page")
	flags.IntVar(&settings.CacheBytes, "cache-bytes", 0, "limit of a cache that the engine manages")
	flags.IntVar(&settings.LogBytes, "log-bytes", 0, "amount of new data in the log that starts a checkpoint")
	profileDir := flags.String("profile", "", "directory for profiles")
	summaryDir := flags.String("summarize-profiles", "", "directory with the profiles of all runs of one case")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *describeEngines {
		description, err := describe()
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(description)
	}
	if *summaryDir != "" {
		return summarizeProfiles(*summaryDir, EngineKind(*engine))
	}
	if *engine == "" || *planPath == "" || *dataDir == "" || *resultPath == "" || *latencyPath == "" || settings.PageBytes <= 0 || settings.CacheBytes <= 0 || settings.LogBytes <= 0 {
		return errors.New("engine, plan, data, result, latencies, page-bytes, cache-bytes, and log-bytes are required")
	}
	plan, err := readPlan(*planPath)
	if err != nil {
		return err
	}
	d := &driver{plan: plan, kind: EngineKind(*engine), dataDir: *dataDir, settings: settings, profile: &profile{dir: *profileDir}}
	steps, err := d.run()
	if err != nil {
		return err
	}
	if err := d.profile.finish(); err != nil {
		return err
	}
	if d.latencies != nil {
		if err := writeLatencies(*latencyPath, d.latencies); err != nil {
			return err
		}
	}
	data, err := json.Marshal(driverResult{Steps: steps, PeakMemoryBytes: d.peakMemory})
	if err != nil {
		return err
	}
	return os.WriteFile(*resultPath, data, 0600)
}

type driverResult struct {
	Steps           []stepResult `json:"steps"`
	PeakMemoryBytes uint64       `json:"peak_memory_bytes,omitempty"`
}

type engineDescription struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	MaxKeyBytes int      `json:"max_key_bytes,omitempty"`
	Operations  []string `json:"operations"`
}

type description struct {
	Runtime  string              `json:"runtime"`
	Profiles bool                `json:"profiles"`
	Engines  []engineDescription `json:"engines"`
}

func describe() (description, error) {
	result := description{Runtime: runtime.Version(), Profiles: true}
	versions := make(map[string]string)
	if build, ok := debug.ReadBuildInfo(); ok {
		for _, module := range build.Deps {
			versions[module.Path] = module.Version
		}
	}
	for _, kind := range engineKinds {
		dataDir, err := os.MkdirTemp("", "kvbench-describe-")
		if err != nil {
			return description{}, err
		}
		engine, err := openEngine(kind, dataDir, DurabilityNoCommitSync, 1, Settings{})
		if err != nil {
			return description{}, errors.Join(err, os.RemoveAll(dataDir))
		}
		entry := engineDescription{Name: string(kind), Operations: supportedOperations(engine)}
		switch kind {
		case EngineKVLite:
			entry.Version = versions["github.com/Issaminu/kvlite"]
		case EngineBBolt:
			entry.Version = versions["go.etcd.io/bbolt"]
		case EnginePebble:
			entry.Version = versions["github.com/cockroachdb/pebble/v2"]
		case EngineBadger:
			entry.Version = versions["github.com/dgraph-io/badger/v4"]
			entry.MaxKeyBytes = 65_000
		}
		if err := errors.Join(engine.Close(), os.RemoveAll(dataDir)); err != nil {
			return description{}, err
		}
		result.Engines = append(result.Engines, entry)
	}
	return result, nil
}
