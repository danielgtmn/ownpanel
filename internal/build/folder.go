package build

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// The folder of a site in its repository (#146): a site built from a
// monorepo lives in a folder such as apps/web. Builds run from the root of
// the repository (so the workspace installs as a whole); the folder is
// where the site's output folder is found.
//
// The folder is stored with the site's source and used in paths and in the
// proposed build commands (cd apps/web), so it is held to a much stricter
// form than a path has to be: a clean relative path of plain names made
// of letters, digits, ".", "_" and "-", no name starting with "-" or ".."
// or being ".git", within the limits below. CleanFolder is called when it
// is saved and again whenever it is used.

const (
	// MaxFolderBytes bounds the whole folder, MaxFolderDepth its names,
	// MaxFolderName each name.
	MaxFolderBytes = 200
	MaxFolderDepth = 8
	MaxFolderName  = 100
)

// ErrFolder is wrapped by every error of CleanFolder.
var ErrFolder = errors.New("not a valid folder")

// badFolder is an error of CleanFolder: a sentence for people that is
// ErrFolder for errors.Is.
type badFolder string

func (e badFolder) Error() string        { return string(e) }
func (e badFolder) Is(target error) bool { return target == ErrFolder }

func folderError(format string, args ...any) error {
	return badFolder(fmt.Sprintf(format, args...))
}

// CleanFolder checks the folder of a site in its repository and returns it
// in its plain form: "" for the root of the repository (also for "" and
// "."), else names joined by "/" without a leading or trailing slash.
func CleanFolder(folder string) (string, error) {
	f := strings.TrimSpace(folder)
	if f == "" || f == "." || f == "./" {
		return "", nil
	}
	if len(f) > MaxFolderBytes {
		return "", folderError("the folder is longer than %d characters", MaxFolderBytes)
	}
	if strings.HasPrefix(f, "/") {
		return "", folderError("the folder must be a folder inside the repository, not an absolute path")
	}
	f = strings.TrimPrefix(f, "./")
	f = strings.TrimSuffix(f, "/")
	names := strings.Split(f, "/")
	if len(names) > MaxFolderDepth {
		return "", folderError("the folder is more than %d levels deep", MaxFolderDepth)
	}
	for _, n := range names {
		switch {
		case n == "":
			return "", folderError("the folder has an empty name in it (two slashes)")
		case n == "." || n == "..":
			return "", folderError("the folder must not contain \".\" or \"..\"")
		case strings.HasPrefix(n, "-"):
			return "", folderError("no name in the folder may start with \"-\"")
		case strings.EqualFold(n, ".git"):
			return "", folderError("the folder must not be inside .git")
		case len(n) > MaxFolderName:
			return "", folderError("a name in the folder is longer than %d characters", MaxFolderName)
		}
		for i := 0; i < len(n); i++ {
			c := n[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
				return "", folderError("the folder may only contain letters, digits and . _ - / (not in %q)", n)
			}
		}
	}
	clean := strings.Join(names, "/")
	if path.Clean(clean) != clean {
		return "", folderError("the folder is not in its plain form")
	}
	return clean, nil
}

// OutputIn is the output folder of a site whose files are in folder (as
// CleanFolder returns it), relative to the root of the repository: output
// (relative to the folder) inside it.
func OutputIn(folder, output string) (string, error) {
	f, err := CleanFolder(folder)
	if err != nil {
		return "", err
	}
	out, err := CleanOutput(output)
	if err != nil {
		return "", err
	}
	if f == "" {
		return out, nil
	}
	return path.Join(f, out), nil
}

// IsDockerfileName tells whether a file name looks like a Dockerfile:
// Dockerfile or Containerfile, also with a suffix (Dockerfile.prod) or a
// prefix (web.Dockerfile), in any case; not files next to one such as
// Dockerfile.dockerignore or Dockerfile.md.
func IsDockerfileName(name string) bool {
	low := strings.ToLower(name)
	for _, n := range []string{"dockerfile", "containerfile"} {
		if low == n || strings.HasSuffix(low, "."+n) {
			return true
		}
		if suffix, ok := strings.CutPrefix(low, n+"."); ok && suffix != "" && !notDockerfile[path.Ext("."+suffix)] {
			return true
		}
	}
	return false
}

// notDockerfile are the endings of files named like a Dockerfile that are
// something else.
var notDockerfile = map[string]bool{
	".dockerignore": true, ".containerignore": true, ".md": true, ".txt": true, ".rst": true, ".json": true,
	".yml": true, ".yaml": true, ".toml": true, ".sh": true, ".ps1": true, ".bak": true, ".orig": true, ".swp": true,
}

// CleanDockerfile checks the path of a Dockerfile in a repository (the
// one an app site is built from, chosen among those a proposal found) and
// returns it in its plain form: "" for none (recognise it), else a folder
// as CleanFolder allows it and a name IsDockerfileName accepts, such as
// "apps/web/Dockerfile".
func CleanDockerfile(p string) (string, error) {
	f := strings.TrimSpace(p)
	if f == "" {
		return "", nil
	}
	if !IsDockerfileName(path.Base(f)) || strings.HasSuffix(f, "/") {
		return "", folderError("the file must be a Dockerfile (Dockerfile, Containerfile or a name such as Dockerfile.prod)")
	}
	// A path to a file follows the rules of a folder (CleanFolder).
	clean, err := CleanFolder(f)
	if err != nil {
		return "", err
	}
	if clean == "" || !IsDockerfileName(path.Base(clean)) {
		return "", folderError("the Dockerfile's path is not valid")
	}
	return clean, nil
}
