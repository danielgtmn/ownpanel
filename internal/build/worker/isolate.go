package worker

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

// IsolateCommand is the command of ownpaneld that runs a Podman command of
// an image build in a view of the server that shows only the build's own
// slot (Isolate, isolate_linux.go). The build service runs it inside
// `podman unshare`, where it is root of the build user's namespace and so
// may make a mount namespace of its own: no root on the server, no setuid
// helper beyond Podman's newuidmap.
//
// Why: the Dockerfile and the images it names are untrusted, and the
// container runtime resolves some of what they name on the server, as the
// build user, outside any container: an image "transport" such as
// oci-archive:/path or containers-storage:[…] in FROM or COPY --from is read
// even with --pull=never. The check of the Dockerfile refuses those, but a
// parser that reads a file differently from Buildah's could let one pass.
// In this view the build disk is an empty memory file system with only the
// build's own slot bound back, and the build service's runtime folder and
// home are empty too: other slots (their sources, secrets and image
// stores), the results of other builds, the caches of sites and the build
// images are simply not there.
const IsolateCommand = "build-isolate"

// IsolateArgs is the command line that runs argv (a Podman command, its
// binary first) for the slot: self is the ownpaneld binary, work the build
// disk, hide more folders to empty.
func IsolateArgs(self, work, slot string, hide []string, argv []string) []string {
	out := []string{self, IsolateCommand, "-work", work, "-slot", slot}
	for _, h := range hide {
		out = append(out, "-hide", h)
	}
	return append(append(out, "--"), argv...)
}

// isolation is a parsed IsolateCommand.
type isolation struct {
	work, slot string
	hide       []string
	argv       []string
}

func parseIsolate(args []string) (isolation, error) {
	var iso isolation
	for len(args) > 0 {
		switch args[0] {
		case "--":
			iso.argv = args[1:]
			args = nil
			continue
		case "-work", "-slot", "-hide":
			if len(args) < 2 {
				return iso, errors.New(args[0] + " needs a value")
			}
			switch args[0] {
			case "-work":
				iso.work = args[1]
			case "-slot":
				iso.slot = args[1]
			default:
				iso.hide = append(iso.hide, args[1])
			}
			args = args[2:]
		default:
			return iso, errors.New("unknown argument " + args[0])
		}
	}
	clean := func(p string) bool {
		return filepath.IsAbs(p) && filepath.Clean(p) == p && p != "/" && !strings.ContainsAny(p, "\x00\n")
	}
	switch {
	case !clean(iso.work):
		return iso, errors.New("the build disk must be a plain absolute path")
	case !clean(iso.slot) || filepath.Dir(iso.slot) != filepath.Join(iso.work, dirSlots):
		return iso, errors.New("the slot must be a folder of the build disk's slots")
	case len(iso.argv) == 0 || !filepath.IsAbs(iso.argv[0]):
		return iso, errors.New("the command must be given with its absolute path")
	}
	for _, h := range iso.hide {
		if !clean(h) || h == iso.work || strings.HasPrefix(iso.slot+"/", h+"/") {
			return iso, errors.New("a folder to hide must be a plain absolute path that does not hold the slot")
		}
	}
	slices.Sort(iso.hide)
	return iso, nil
}
