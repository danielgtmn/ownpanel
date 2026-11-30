package backup

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/backup/repo"
)

// Sites left out of backups are not in the stream, and not reported as
// left out either; a site whose name only starts the same stays.
func TestWriteTreeExcept(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"blog/releases/r1/index.html", "blog2/releases/r1/index.html", "shop/releases/r1/index.html"} {
		os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(root, f), []byte("x"), 0o644)
	}
	os.WriteFile(filepath.Join(root, "shop-file"), []byte("x"), 0o644)
	var buf bytes.Buffer
	if err := WriteTreeExcept(&buf, root, "sites", []string{"blog", "shop-file", "missing"}); err != nil {
		t.Fatal(err)
	}
	recs := tarRecords(t, &buf)
	for name, r := range recs {
		if strings.HasPrefix(name, "sites/blog/") || name == "sites/blog" || name == "sites/shop-file" {
			t.Errorf("left-out entry in the stream: %s", name)
		}
		if _, ok := r[repo.PAXSkipped]; ok {
			t.Errorf("reported as left out: %s", name)
		}
	}
	for _, want := range []string{"sites/blog2/releases/r1/index.html", "sites/shop/releases/r1/index.html"} {
		if recs[want] == nil {
			t.Errorf("missing %s", want)
		}
	}
}
