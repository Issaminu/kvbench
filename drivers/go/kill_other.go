//go:build !unix

package main

import "errors"

func killThisProcess() error {
	return errors.New("this platform has no kill signal")
}
