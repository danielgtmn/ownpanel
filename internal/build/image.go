package build

import (
	"errors"
	"fmt"
	"regexp"
)

// App images (#142). A build of KindImage makes a container image of an
// app instead of a folder of files: from the Dockerfile at the root of the
// source tree when there is one, otherwise from a preset (Presets) the
// build service writes the Dockerfile for. The image is built in the same
// isolated environment as every build (same limits, network rules and
// system call filter); the steps of a Dockerfile are code nobody reviewed,
// like a build command. The finished image is kept by the build service as
// an OCI archive until the panel hands it to the app service
// (GET /builds/{id}/image, internal/appimage).

// Kinds of builds (Spec.Kind).
const (
	// KindFiles runs Spec.Command and keeps the folder Spec.Output (the
	// default; "" means the same).
	KindFiles = "files"
	// KindImage builds the container image of an app.
	KindImage = "image"
)

// Presets of app images (Spec.Preset), used when the source tree has no
// Dockerfile.
const (
	// PresetAuto: recognise the framework (internal/build/presets).
	PresetAuto = ""
	// PresetAstro: Astro with the Node adapter (@astrojs/node, standalone).
	PresetAstro = "astro"
	// PresetNextJS: Next.js run by Node.js (next start, or the standalone
	// server when the site is built with output: 'standalone').
	PresetNextJS = "nextjs"
)

// Presets lists the presets of app images.
var Presets = []string{PresetAstro, PresetNextJS}

// Recipes: how an image was made (Build.Recipe).
const (
	// RecipeDockerfile: the site's own Dockerfile (or Containerfile).
	RecipeDockerfile = "dockerfile"
	// RecipeImage: a ready-made image (Spec.From), fetched as it is.
	RecipeImage = "image"
)

// ReasonImage: an app image could not be made from the source tree (no
// Dockerfile and no preset fits, the Dockerfile asks for something builds
// may not do, or the image is too large).
const ReasonImage = "image"

// Limits of app images.
const (
	// MaxImageBytes bounds an image as it is unpacked (all its layers),
	// and MaxImageArchiveBytes the archive it is handed over in. The
	// layers travel uncompressed, so both are the same.
	MaxImageBytes        int64 = 4 << 30
	MaxImageArchiveBytes int64 = 4 << 30
	// MaxImageLayers bounds the layers of an image.
	MaxImageLayers = 127
	// MaxDockerfileBytes bounds a Dockerfile.
	MaxDockerfileBytes = 256 << 10
	// AppPort is the port the presets' images listen on.
	AppPort = 8080
)

// DockerfileNames are the files a site's own image is built from, the
// first one found at the root of the source tree.
var DockerfileNames = []string{"Dockerfile", "Containerfile"}

// ValidPreset tells whether p can be Spec.Preset.
func ValidPreset(p string) bool {
	return p == PresetAuto || p == PresetAstro || p == PresetNextJS
}

// ImageIDRe matches the ID of an image: the digest of its configuration.
var ImageIDRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// DockerfileError is a Dockerfile the build service refuses to build.
type DockerfileError struct {
	Msg string
	// Missing: a folder the build looks in is not in the tree.
	Missing bool
}

func (e *DockerfileError) Error() string { return e.Msg }

func dockerfileErrorf(line int, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if line > 0 {
		msg = fmt.Sprintf("line %d of the Dockerfile: %s", line, msg)
	}
	return &DockerfileError{Msg: msg}
}

// IsDockerfileError tells whether err is a refused Dockerfile.
func IsDockerfileError(err error) bool {
	var d *DockerfileError
	return errors.As(err, &d)
}
