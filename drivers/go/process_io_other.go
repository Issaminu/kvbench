//go:build !linux

package main

// readProcessIO reports false because only Linux has /proc/self/io.
func readProcessIO() (processIO, bool) {
	return processIO{}, false
}

// readPeakMemory returns 0 because this platform has no peak that belongs to this process only.
func readPeakMemory() uint64 { return 0 }
