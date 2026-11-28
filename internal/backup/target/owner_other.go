//go:build !unix

package target

import "io/fs"

func checkOwner(fs.FileInfo) error { return nil }
