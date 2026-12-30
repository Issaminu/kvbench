// Package runner builds the drivers, runs every case in a new process, and records one sample for each run.
package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Issaminu/kvbench/internal/plan"
)

// manifest is the driver.json file of one driver.
type manifest struct {
	Name    string   `json:"name"`
	Build   []string `json:"build"`
	Engines []string `json:"engines"`

	// NotSupported lists the operations that each engine does not have.
	// Without this list, a mistake in a driver looks like a missing feature of the engine, and its cases disappear from the results.
	NotSupported map[string][]string `json:"not_supported"`
}

// Driver is one built driver program.
type Driver struct {
	Name     string
	Runtime  string
	Profiles bool // The driver can record and summarize profiles.
	Binary   string
}

// Engine is one database in one driver.
type Engine struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Operations  []string `json:"operations"`
	MaxKeyBytes int      `json:"max_key_bytes"`
	Driver      *Driver  `json:"-"`
}

// EngineNames returns the engines of all drivers in driversDir.
func EngineNames(driversDir string) ([]string, error) {
	manifests, err := readManifests(driversDir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, dir := range slices.Sorted(maps.Keys(manifests)) {
		manifest := manifests[dir]
		names = append(names, manifest.Engines...)
	}
	return names, nil
}

func readManifests(driversDir string) (map[string]manifest, error) {
	paths, err := filepath.Glob(filepath.Join(driversDir, "*", "driver.json"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s has no driver.json files", driversDir)
	}
	manifests := make(map[string]manifest)
	owner := make(map[string]string)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var m manifest
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if m.Name == "" || len(m.Build) == 0 || len(m.Engines) == 0 {
			return nil, fmt.Errorf("%s: name, build, and engines are required", path)
		}
		for _, engine := range m.Engines {
			if other, ok := owner[engine]; ok {
				return nil, fmt.Errorf("engine %q is in drivers %q and %q", engine, other, m.Name)
			}
			owner[engine] = m.Name
		}
		for engine := range m.NotSupported {
			if !slices.Contains(m.Engines, engine) {
				return nil, fmt.Errorf("%s: not_supported has the unknown engine %q", path, engine)
			}
		}
		manifests[filepath.Dir(path)] = m
	}
	return manifests, nil
}

// BuildEngines builds the drivers of the named engines in outputDir, and returns the engines in the same order.
func BuildEngines(ctx context.Context, driversDir, outputDir string, names []string) ([]*Engine, error) {
	return loadEngines(ctx, driversDir, outputDir, names, true)
}

// loadEngines returns the named engines of the drivers in outputDir. It builds the drivers first if build is set.
func loadEngines(ctx context.Context, driversDir, outputDir string, names []string, build bool) ([]*Engine, error) {
	manifests, err := readManifests(driversDir)
	if err != nil {
		return nil, err
	}
	built := make(map[string]*Engine)
	for dir, manifest := range manifests {
		if !slices.ContainsFunc(manifest.Engines, func(name string) bool { return slices.Contains(names, name) }) {
			continue
		}
		engines, err := loadDriver(ctx, dir, outputDir, manifest, build)
		if err != nil {
			return nil, fmt.Errorf("driver %s: %w", manifest.Name, err)
		}
		for _, engine := range engines {
			built[engine.Name] = engine
		}
	}
	var engines []*Engine
	for _, name := range names {
		engine, ok := built[name]
		if !ok {
			return nil, fmt.Errorf("no driver has the engine %q", name)
		}
		if slices.Contains(engines, engine) {
			return nil, fmt.Errorf("engine %q is selected twice", name)
		}
		engines = append(engines, engine)
	}
	return engines, nil
}

func loadDriver(ctx context.Context, dir, outputDir string, manifest manifest, build bool) ([]*Engine, error) {
	outputDir, err := filepath.Abs(outputDir)
	if err != nil {
		return nil, err
	}
	driver := &Driver{Name: manifest.Name, Binary: filepath.Join(outputDir, "driver-"+manifest.Name)}
	if build {
		args := slices.Clone(manifest.Build)
		for i := range args {
			args[i] = strings.ReplaceAll(args[i], "{output}", driver.Binary)
		}
		command := exec.CommandContext(ctx, args[0], args[1:]...)
		command.Dir = dir
		if output, err := command.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("build: %w\n%s", err, output)
		}
	}
	var stderr bytes.Buffer
	describe := exec.CommandContext(ctx, driver.Binary, "--describe")
	describe.Stderr = &stderr
	data, err := describe.Output()
	if err != nil {
		return nil, fmt.Errorf("describe: %w\n%s", err, &stderr)
	}
	var description struct {
		Runtime  string    `json:"runtime"`
		Profiles bool      `json:"profiles"`
		Engines  []*Engine `json:"engines"`
	}
	if err := json.Unmarshal(data, &description); err != nil {
		return nil, fmt.Errorf("describe: %w", err)
	}
	driver.Runtime, driver.Profiles = description.Runtime, description.Profiles
	var names []string
	for _, engine := range description.Engines {
		if err := checkOperations(engine, manifest.NotSupported[engine.Name]); err != nil {
			return nil, err
		}
		engine.Driver = driver
		names = append(names, engine.Name)
	}
	if !slices.Equal(names, manifest.Engines) {
		return nil, errors.New("driver.json and --describe have different engines")
	}
	return description.Engines, nil
}

// checkOperations compares the operations of a built engine with the operations that driver.json excludes.
func checkOperations(engine *Engine, notSupported []string) error {
	for _, name := range slices.Concat(engine.Operations, notSupported) {
		if !slices.Contains(plan.OpNames(), name) {
			return fmt.Errorf("engine %s has the unknown operation %q", engine.Name, name)
		}
	}
	for _, name := range plan.OpNames() {
		supported, excluded := slices.Contains(engine.Operations, name), slices.Contains(notSupported, name)
		if !supported && !excluded {
			return fmt.Errorf("engine %s does not have the operation %q, and not_supported in driver.json does not list it", engine.Name, name)
		}
		if supported && excluded {
			return fmt.Errorf("engine %s has the operation %q, but not_supported in driver.json lists it", engine.Name, name)
		}
	}
	return nil
}
