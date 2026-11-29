//go:build !linux

package appdata

import (
	"errors"
	"io"
)

var errLinux = errors.New("the data of apps is only kept on Linux")

// Pack is only implemented on Linux.
func Pack(io.Writer, string, string, int, PackOptions) error { return errLinux }

// Unpack is only implemented on Linux.
func Unpack(io.Reader, string, string, int, bool) (Stats, error) { return Stats{}, errLinux }

// Swap is only implemented on Linux.
func Swap(string) error { return errLinux }

// Clean is only implemented on Linux.
func Clean(string) error { return errLinux }

// Prepare is only implemented on Linux.
func Prepare(string, int) error { return errLinux }

// Repair is only implemented on Linux.
func Repair(string, int) error { return errLinux }

// Drop is only implemented on Linux.
func Drop(string) error { return errLinux }

// RemoveRestore is only implemented on Linux.
func RemoveRestore(string) error { return errLinux }
