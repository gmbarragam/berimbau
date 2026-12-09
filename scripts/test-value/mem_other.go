//go:build !linux

package main

import "errors"

const memCapSupported = false

func groupRSS(pgid int) (int64, error) {
	return 0, errors.New("no memory measurement on this platform")
}
