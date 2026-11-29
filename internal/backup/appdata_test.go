package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// dataStream is an app's data stream (format 1) with one file f.
func dataStream(app string) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	top := "app-data/" + app
	tw.WriteHeader(&tar.Header{Name: top + "/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: time.Unix(1, 0)})
	tw.WriteHeader(&tar.Header{Name: top + "/files/", Typeflag: tar.TypeDir, Mode: 0o777, ModTime: time.Unix(1, 0)})
	tw.WriteHeader(&tar.Header{Name: top + "/files/f", Typeflag: tar.TypeReg, Mode: 0o600, Size: 2, ModTime: time.Unix(1, 0)})
	tw.Write([]byte("hi"))
	tw.WriteHeader(&tar.Header{Name: top + "/format-1", Typeflag: tar.TypeReg, Mode: 0o600})
	tw.WriteHeader(&tar.Header{Name: top + "/owners", Typeflag: tar.TypeReg, Mode: 0o600})
	tw.Close()
	return b.Bytes()
}

func entryNames(t *testing.T, data []byte) []string {
	t.Helper()
	var names []string
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if err != nil {
			return names
		}
		n := h.Name
		if _, ok := h.PAXRecords["OWNPANEL.skipped"]; ok {
			n += " (skipped)"
		}
		names = append(names, n)
	}
}

// No app makes the backup fail: one whose data cannot be had is left out,
// one whose stream breaks off in the middle (or holds what the format does
// not allow) ends with its owners reported as left out, and the next app
// comes whole (#147 review H1).
func TestWriteAppData(t *testing.T) {
	broken := dataStream("cut")
	broken = broken[:512*4+100] // after its file, before its end
	streams := map[string][]byte{
		"acme": dataStream("acme"),
		"blog": dataStream("blog"),
		"cut":  broken,
		// Claims to be another app's data.
		"evil": dataStream("acme"),
		// Whole, but its helper ends with an error (#147 re-check L-d).
		// (without the tar's end, which Check does not read).
		"late": dataStream("late")[:len(dataStream("late"))-1024],
	}
	src := AppDataSource{
		Apps: func(context.Context) ([]string, error) {
			return []string{"blog", "acme", "down", "../x", "evil", "cut", "skip", "late"}, nil
		},
		Write: func(_ context.Context, app string, w io.Writer) error {
			if app == "down" {
				return errors.New("the app service is down")
			}
			if _, err := w.Write(streams[app]); err != nil {
				return err
			}
			if app == "cut" {
				return errors.New("the app service went away")
			}
			if app == "late" {
				return errors.New("exit status 1")
			}
			return nil
		},
	}
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	st, err := WriteAppData(context.Background(), tw, src, true, []string{"skip"})
	if err != nil {
		t.Fatal(err)
	}
	tw.Close()
	if st.Apps != 3 || st.Files != 3 || len(st.Left) != 1 || strings.Join(st.Failed, ",") != "cut,down,evil" ||
		strings.Join(st.Warned, ",") != "late" || st.WarnedErr == nil {
		t.Errorf("%+v", st)
	}
	got := strings.Join(entryNames(t, out.Bytes()), ",")
	for _, want := range []string{
		"app-data/,app-data/acme/,app-data/acme/files/,app-data/acme/files/f,app-data/acme/format-1,app-data/acme/owners,",
		"app-data/blog/owners",
		"app-data/cut/files/f,app-data/cut/owners (skipped)",
		"app-data/late/format-1,app-data/late/owners",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, "app-data/down") {
		t.Errorf("the app whose data could not be had left entries: %s", got)
	}
	// The other app's data under "evil" never went in as evil's.
	if strings.Contains(got, "app-data/evil/files") {
		t.Errorf("evil: %s", got)
	}
}
