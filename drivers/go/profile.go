package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime/pprof"
	"runtime/trace"
)

// profile records the timed steps of one process. An empty directory records nothing.
type profile struct {
	dir     string
	cpu     *os.File
	trace   *os.File
	started bool
}

// start begins the profiles before the first timed step. Later timed steps continue the same profiles.
func (p *profile) start() error {
	if p.dir == "" || p.started {
		return nil
	}
	p.started = true
	var err error
	if p.cpu, err = os.Create(filepath.Join(p.dir, "cpu.pprof")); err != nil {
		return err
	}
	if p.trace, err = os.Create(filepath.Join(p.dir, "trace.out")); err != nil {
		return err
	}
	if err := pprof.StartCPUProfile(p.cpu); err != nil {
		return err
	}
	return trace.Start(p.trace)
}

// finish stops the profiles and writes the allocation profile of the complete process.
func (p *profile) finish() error {
	if !p.started {
		return nil
	}
	trace.Stop()
	pprof.StopCPUProfile()
	memory, err := os.Create(filepath.Join(p.dir, "memory.pprof"))
	if err != nil {
		return err
	}
	return errors.Join(pprof.Lookup("allocs").WriteTo(memory, 0), memory.Close(), p.cpu.Close(), p.trace.Close())
}
