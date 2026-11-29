//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd

package gitsafety

import (
	"errors"
	"os"
)

var errWouldBlock = errors.New("would block")

func flock(file *os.File, shared bool) error {
	return ErrLockUnsupported
}
func funlock(file *os.File) error { return nil }
