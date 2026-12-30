package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/Issaminu/kvbench/internal/report"
)

// profileCases repeats each case with profiles after all normal measurements.
func profileCases(ctx context.Context, cases []*compiledCase, engines []*Engine, options Options, log io.Writer) error {
	root := filepath.Join(options.ResultsDir, report.ProfileDir)
	var profiles []report.ProfileEntry
	for _, c := range cases {
		for _, engine := range engines {
			if ok, _ := c.supportedBy(engine); !ok || !slices.Contains(options.ProfileEngines, engine.Name) {
				continue
			}
			if !engine.Driver.Profiles {
				fmt.Fprintf(log, "Skip the profiles of %s: its driver does not record them\n", engine.Name)
				continue
			}
			entry := report.ProfileEntry{ID: fmt.Sprintf("%04d", len(profiles)+1), Mode: c.Mode, Case: c.Name, Engine: engine.Name, Repeats: options.ProfileRepeats}
			fmt.Fprintf(log, "Profile %s: %s %s %s\n", entry.ID, c.Mode, c.Name, engine.Name)
			dir := filepath.Join(root, entry.ID)
			for repeat := range options.ProfileRepeats {
				repeatDir := filepath.Join(dir, strconv.Itoa(repeat+1))
				if err := os.MkdirAll(repeatDir, 0755); err != nil {
					return err
				}
				if _, err := c.run(ctx, engine, options.DataDir, options.Settings, options.Launcher, repeatDir); err != nil {
					return err
				}
			}
			// Only the driver knows the format of its profiles and the function names of its engines.
			summarize := exec.CommandContext(ctx, engine.Driver.Binary, "--engine", engine.Name, "--summarize-profiles", dir)
			if output, err := summarize.CombinedOutput(); err != nil {
				return fmt.Errorf("profile %s: %w\n%s", entry.ID, err, output)
			}
			profiles = append(profiles, entry)
		}
	}
	if len(profiles) == 0 {
		return nil
	}
	// Keep the driver programs, because source and assembly views of a profile need them.
	for _, engine := range engines {
		if !slices.ContainsFunc(profiles, func(entry report.ProfileEntry) bool { return entry.Engine == engine.Name }) {
			continue
		}
		data, err := os.ReadFile(engine.Driver.Binary)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(root, filepath.Base(engine.Driver.Binary)), data, 0755); err != nil {
			return err
		}
	}
	return report.WriteProfileIndex(options.ResultsDir, profiles)
}
