// Command kvbench runs the benchmarks of benchmarks/*.json on the drivers of drivers/*.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Issaminu/kvbench/benchmarks"
	"github.com/Issaminu/kvbench/internal/report"
	"github.com/Issaminu/kvbench/internal/runner"
	"github.com/Issaminu/kvbench/internal/suite"
)

const usage = `usage: kvbench COMMAND [options]

  list     print the selected cases
  check    run each case one time and check its results, without measurements
  run      measure the selected cases and write a report
  report   write the report of an existing results directory again

  build    build the drivers for the round command
  round    measure the selected cases one time, and print the results for import
  import   read the output of all rounds from standard input, and write a report

For the options, use: kvbench COMMAND -h`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	command, args := args[0], args[1:]
	flags := flag.NewFlagSet("kvbench "+command, flag.ContinueOnError)
	var options runner.Options
	var engines, profileEngines, builtDir string
	selection := func(defaultScale string) {
		flags.StringVar(&options.Scale, "scale", defaultScale, strings.Join(suite.Scales, ", "))
		flags.StringVar(&options.Workload, "workloads", "all", strings.Join(suite.Workloads, ", "))
		flags.StringVar(&options.Case, "case", "", "one exact case name")
		flags.StringVar(&options.Mode, "mode", "", "one durability mode: "+strings.Join(suite.Modes, " or "))
	}
	drivers := func() {
		flags.StringVar(&options.DriversDir, "drivers", "drivers", "directory of the drivers")
		flags.StringVar(&engines, "engines", "", "engines, separated by commas (default: all)")
		flags.StringVar(&options.Launcher, "launcher", "", "program that starts each driver process")
	}
	reporting := func() {
		flags.StringVar(&options.ResultsDir, "results", "", "results directory (default for a new run: results/DATE-TIME)")
		flags.StringVar(&options.Baseline, "baseline", "", "engine that the report compares with the others (default for a new run: kvlite)")
	}
	switch command {
	case "list":
		selection("large")
	case "check":
		selection("test")
		drivers()
	case "run":
		selection("light")
		drivers()
		reporting()
		flags.StringVar(&options.DataDir, "data", os.TempDir(), "directory for the database files")
		flags.IntVar(&options.Rounds, "rounds", 0, "measured rounds (default: 6 for light, 10 for medium, 15 for large)")
		flags.IntVar(&options.WarmupRounds, "warmup-rounds", 1, "rounds before the measurement")
		flags.StringVar(&profileEngines, "profile-engines", "", "engines to profile after the measurement, separated by commas")
		flags.IntVar(&options.ProfileRepeats, "profile-repeats", 5, "profiled runs of each case")
	case "report", "import":
		reporting()
	case "build":
		drivers()
		flags.StringVar(&builtDir, "built", "", "directory for the drivers")
	case "round":
		selection("light")
		drivers()
		flags.StringVar(&builtDir, "built", "", "directory with the drivers of kvbench build")
		flags.StringVar(&options.DataDir, "data", os.TempDir(), "directory for the database files")
	default:
		return errors.New(usage)
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if command == "report" || command == "import" {
		if options.ResultsDir == "" {
			return errors.New("select the directory with -results")
		}
		if command == "import" {
			if err := report.Import(os.Stdin, options.ResultsDir); err != nil {
				return err
			}
		}
		return report.Write(options.ResultsDir, options.Baseline, os.Stdout)
	}
	if (command == "build" || command == "round") && builtDir == "" {
		return errors.New("select the directory of the drivers with -built")
	}
	if options.Mode != "" && !slices.Contains(suite.Modes, options.Mode) {
		return fmt.Errorf("unknown durability mode %q", options.Mode)
	}
	if engines == "" && command != "list" {
		var err error
		if options.Engines, err = runner.EngineNames(options.DriversDir); err != nil {
			return err
		}
	} else {
		options.Engines = strings.Split(engines, ",")
	}
	if command == "build" {
		return runner.Build(ctx, options, builtDir)
	}
	cases, err := suite.Select(benchmarks.Files, options.Scale, options.Workload)
	if err != nil {
		return err
	}
	if command == "list" {
		return list(cases, options)
	}
	if options.Settings, err = suite.ReadSettings(benchmarks.Files); err != nil {
		return err
	}
	if command == "round" {
		return runner.Round(ctx, cases, options, builtDir, os.Stdout)
	}
	if command == "check" {
		return runner.Check(ctx, cases, options, os.Stdout)
	}
	if options.Scale == "test" {
		return errors.New("the test scale is too small for measurements: use kvbench check")
	}
	if options.ResultsDir == "" {
		options.ResultsDir = filepath.Join("results", time.Now().Format("20060102-150405"))
	}
	if options.Rounds == 0 {
		options.Rounds = map[string]int{"light": 6, "medium": 10, "large": 15}[options.Scale]
	}
	if profileEngines != "" {
		options.ProfileEngines = strings.Split(profileEngines, ",")
	}
	if err := runner.Run(ctx, cases, options, os.Stdout); err != nil {
		return err
	}
	fmt.Printf("Results: %s\n\n", options.ResultsDir)
	return report.Write(options.ResultsDir, "", os.Stdout)
}

func list(cases []suite.Case, options runner.Options) error {
	found := false
	for _, c := range cases {
		for _, mode := range c.Modes {
			if (options.Case == "" || options.Case == c.Name) && (options.Mode == "" || options.Mode == mode) {
				fmt.Printf("%s %s\n", mode, c.Name)
				found = true
			}
		}
	}
	if !found {
		return errors.New("no case matches the selection")
	}
	return nil
}
