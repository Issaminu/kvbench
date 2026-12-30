//go:build linux

package main

import (
	"bufio"
	"bytes"
	"os"
	"strconv"
	"strings"
)

// readProcessIO reads the write counters of this process from /proc/self/io.
// write_bytes counts the bytes that this process sent to storage. syscw counts
// write system calls, including writes to sockets.
func readProcessIO() (processIO, bool) {
	file, err := os.Open("/proc/self/io")
	if err != nil {
		return processIO{}, false
	}
	defer file.Close()
	var counters processIO
	found := 0
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		name, value, ok := strings.Cut(scanner.Text(), ": ")
		if !ok {
			continue
		}
		number, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		if err != nil {
			continue
		}
		switch name {
		case "syscw":
			counters.writeCalls = number
			found++
		case "write_bytes":
			counters.storageWrittenBytes = number
			found++
		}
	}
	return counters, scanner.Err() == nil && found == 2
}

// readPeakMemory returns the largest resident memory of this process in bytes, or 0 if it is not known.
// It does not use getrusage, because that value can include the memory of the process that started this one.
func readPeakMemory() uint64 {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for line := range bytes.Lines(status) {
		if value, ok := bytes.CutPrefix(line, []byte("VmHWM:")); ok {
			kibibytes, _ := strconv.ParseUint(string(bytes.TrimSpace(bytes.TrimSuffix(bytes.TrimSpace(value), []byte("kB")))), 10, 64)
			return kibibytes * 1024
		}
	}
	return 0
}
