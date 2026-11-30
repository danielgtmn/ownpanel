package apps

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unitValues returns every value of key in the [Service] section of the
// unit file name in deploy/, split on white space.
func unitValues(t *testing.T, name, key string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "deploy", name))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	section := ""
	for line := range strings.SplitSeq(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && section == "[Service]" && k == key {
			out = append(out, strings.Fields(v)...)
		}
	}
	return out
}

// The apps' disk (their data and the sockets of databases, #249) is not
// even visible to the services that never need it: they reach apps only
// through the app service's socket (or, Caddy, over their ports). The
// sockets of databases must be traversable for the apps' id ranges, so
// only the units keep the panel's, the web server's and the mail
// service's users away from them.
func TestUnitsHideTheAppDisk(t *testing.T) {
	for _, unit := range []string{"ownpaneld.service", "ownpanel-caddy.service", "ownpanel-mail.service", "ownpanel-backup.service", "ownpanel-build.service"} {
		if paths := unitValues(t, unit, "InaccessiblePaths"); !slices.Contains(paths, "-/var/lib/ownpanel-apps") {
			t.Errorf("%s does not hide /var/lib/ownpanel-apps: InaccessiblePaths=%s", unit, strings.Join(paths, " "))
		}
	}
	// The app service and the runtime need the disk itself; they hide only
	// its image file.
	for _, unit := range []string{"ownpanel-apps.service", "ownpanel-apps-runtime.service"} {
		paths := unitValues(t, unit, "InaccessiblePaths")
		if slices.ContainsFunc(paths, func(p string) bool { return strings.TrimPrefix(p, "-") == "/var/lib/ownpanel-apps" }) {
			t.Errorf("%s hides the app disk it needs", unit)
		}
		if !slices.Contains(paths, "-/var/lib/ownpanel-apps/disk.img") {
			t.Errorf("%s does not hide the image of the app disk", unit)
		}
	}
}
