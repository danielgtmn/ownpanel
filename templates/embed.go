package templates

import (
	"embed"
	"io/fs"
)

// The built-in templates: every folder of this directory (see the package
// documentation). A folder needs all three files; the pattern fails the
// build if no template exists at all.
//
//go:embed */template.json */icon.svg */README.md
var files embed.FS

func builtin() fs.FS { return files }
