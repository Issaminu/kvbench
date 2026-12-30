//go:build unix

package main

import (
	"os"
	"syscall"
)

// killThisProcess ends the process without a clean close of the database.
func killThisProcess() error {
	if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
		return err
	}
	select {}
}
