package build

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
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
)

// ReasonImage: an app image could not be made from the source tree (no
// Dockerfile and no preset fits, the Dockerfile asks for something builds
// may not do, or the image is too large).
const ReasonImage = "image"

// Limits of app images.
const (
	// MaxImageBytes bounds an image as it is unpacked (all its layers).
	MaxImageBytes int64 = 2 << 30
	// MaxImageArchiveBytes bounds the archive the image is handed over in
	// (its layers compressed).
	MaxImageArchiveBytes int64 = 1 << 30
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
type DockerfileError struct{ Msg string }

func (e *DockerfileError) Error() string { return e.Msg }

func dockerfileErrorf(line int, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if line > 0 {
		msg = fmt.Sprintf("line %d of the Dockerfile: %s", line, msg)
	}
	return &DockerfileError{Msg: msg}
}

// CheckDockerfile refuses a Dockerfile that asks for what builds may not
// do. The steps of a Dockerfile run like a build command, in the same
// container limits; what is refused here are the options that would reach
// past them:
//
//   - RUN --network (e.g. the server's own network) and RUN --security
//     (insecure mode), and RUN --device;
//   - RUN --mount of any type but secret: bind and cache mounts are
//     resolved on the server by the container runtime, outside the
//     container, and several of its versions had bugs that let them reach
//     other folders of the build user (CVE-2024-1753, CVE-2024-9675);
//   - ADD of a Git repository (the runtime would run git on the server);
//   - parser directives other than escape and syntax/check (which are
//     ignored).
//
// Every physical line is also checked as if it began an instruction, so a
// line that the container runtime splits differently than this parser
// (continuations, heredocs) is still seen. The messages name the line and
// the option, never other content.
func CheckDockerfile(data []byte) error {
	switch {
	case len(data) > MaxDockerfileBytes:
		return dockerfileErrorf(0, "the Dockerfile is larger than %d KB", MaxDockerfileBytes>>10)
	case !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0:
		return dockerfileErrorf(0, "the Dockerfile is not text")
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	escape := byte('\\')
	// Parser directives: comments of the form "# key=value" before
	// anything else.
	for _, raw := range lines {
		l := strings.TrimSpace(raw)
		if l == "" {
			break
		}
		key, value, ok := strings.Cut(strings.TrimSpace(strings.TrimPrefix(l, "#")), "=")
		if !strings.HasPrefix(l, "#") || !ok || strings.ContainsAny(strings.TrimSpace(key), " \t") {
			break
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "escape":
			switch v := strings.TrimSpace(value); v {
			case "\\", "`":
				escape = v[0]
			default:
				return dockerfileErrorf(0, "the escape directive must be \\ or `")
			}
		case "syntax", "check":
		default:
			return dockerfileErrorf(0, "the parser directive %q is not supported", strings.TrimSpace(key))
		}
	}
	// Logical lines (continuations joined), then every physical line.
	var cur strings.Builder
	start := 0
	for i, raw := range lines {
		l := strings.TrimRight(raw, " \t")
		if cur.Len() == 0 {
			start = i + 1
			if strings.HasPrefix(strings.TrimSpace(l), "#") {
				continue
			}
		}
		if strings.HasSuffix(l, string(escape)) {
			cur.WriteString(strings.TrimSuffix(l, string(escape)))
			cur.WriteByte(' ')
			continue
		}
		cur.WriteString(l)
		if err := checkInstruction(cur.String(), start); err != nil {
			return err
		}
		cur.Reset()
	}
	if cur.Len() > 0 {
		if err := checkInstruction(cur.String(), start); err != nil {
			return err
		}
	}
	for i, raw := range lines {
		if err := checkInstruction(strings.TrimSuffix(strings.TrimRight(raw, " \t"), string(escape)), i+1); err != nil {
			return err
		}
	}
	return nil
}

// checkInstruction checks one instruction (its flags and, for ADD, its
// sources). Anything that is not RUN, ADD or ONBUILD passes.
func checkInstruction(text string, line int) error {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return nil
	}
	instr := strings.ToUpper(fields[0])
	args := fields[1:]
	if instr == "ONBUILD" {
		if len(args) == 0 {
			return nil
		}
		instr, args = strings.ToUpper(args[0]), args[1:]
	}
	switch instr {
	case "RUN":
		for _, a := range args {
			if !strings.HasPrefix(a, "--") {
				break
			}
			name, value, _ := strings.Cut(strings.TrimPrefix(a, "--"), "=")
			switch strings.ToLower(name) {
			case "mount":
				if err := checkMount(value, line); err != nil {
					return err
				}
			default:
				return dockerfileErrorf(line, "RUN --%s is not allowed in builds on this server", strings.ToLower(name))
			}
		}
	case "ADD":
		for _, a := range args {
			if strings.HasPrefix(a, "--") {
				name, _, _ := strings.Cut(strings.TrimPrefix(a, "--"), "=")
				if strings.EqualFold(name, "keep-git-dir") {
					return dockerfileErrorf(line, "ADD --keep-git-dir is not allowed in builds on this server")
				}
				continue
			}
			low := strings.ToLower(strings.Trim(a, `"[],`))
			if strings.HasPrefix(low, "git@") || strings.HasPrefix(low, "git://") || strings.HasPrefix(low, "ssh://") ||
				((strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")) && (strings.HasSuffix(low, ".git") || strings.Contains(low, ".git#"))) {
				return dockerfileErrorf(line, "ADD of a Git repository is not allowed in builds on this server; clone it in a RUN step instead")
			}
		}
	}
	return nil
}

// checkMount allows only RUN --mount=type=secret with plain options.
func checkMount(value string, line int) error {
	typ := "bind"
	opts := strings.Split(value, ",")
	for _, opt := range opts {
		if k, v, _ := strings.Cut(opt, "="); strings.EqualFold(k, "type") {
			typ = strings.ToLower(v)
		}
	}
	if typ != "secret" {
		return dockerfileErrorf(line, "RUN --mount=type=%s is not allowed in builds on this server (only type=secret is)", typ)
	}
	for _, opt := range opts {
		k, _, _ := strings.Cut(opt, "=")
		switch strings.ToLower(k) {
		case "type", "id", "target", "dst", "destination", "required", "mode", "uid", "gid":
		default:
			return dockerfileErrorf(line, "RUN --mount with the option %q is not allowed in builds on this server", strings.ToLower(k))
		}
	}
	return nil
}

// IsDockerfileError tells whether err is a refused Dockerfile.
func IsDockerfileError(err error) bool {
	var d *DockerfileError
	return errors.As(err, &d)
}
