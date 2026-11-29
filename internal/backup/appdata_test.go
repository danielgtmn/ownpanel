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

	"github.com/danielgtmn/ownpanel/internal/apps"
)

func dataStream(app string, extra ...*tar.Header) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Name: "app-data/" + app + "/", Typeflag: tar.TypeDir, Mode: 0o777, ModTime: time.Unix(1, 0)})
	tw.WriteHeader(&tar.Header{Name: "app-data/" + app + "/f", Typeflag: tar.TypeReg, Mode: 0o600, Size: 2, ModTime: time.Unix(1, 0)})
	tw.Write([]byte("hi"))
	for _, h := range extra {
		tw.WriteHeader(h)
	}
	tw.WriteHeader(&tar.Header{Name: apps.DataOwnersName(app), Typeflag: tar.TypeReg, Mode: 0o600})
	tw.Close()
	return b.Bytes()
}

func TestWriteAppData(t *testing.T) {
	streams := map[string][]byte{
		"acme": dataStream("acme"),
		"blog": dataStream("blog"),
		// Claims to be another app's data.
		"evil": dataStream("acme"),
	}
	src := AppDataSource{
		Apps: func(context.Context) ([]string, error) {
			return []string{"blog", "acme", "down", "../x", "evil", "skip"}, nil
		},
		Write: func(_ context.Context, app string, w io.Writer) error {
			if app == "down" {
				return errors.New("the app service is down")
			}
			_, err := w.Write(streams[app])
			return err
		},
	}
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	st, err := WriteAppData(context.Background(), tw, src, false, []string{"skip"})
	if err == nil || !strings.Contains(err.Error(), "evil") {
		t.Fatalf("a stream of another app's data: %v", err)
	}
	delete(streams, "evil")
	src.Apps = func(context.Context) ([]string, error) { return []string{"blog", "acme", "down", "skip"}, nil }
	out.Reset()
	tw = tar.NewWriter(&out)
	st, err = WriteAppData(context.Background(), tw, src, false, []string{"skip"})
	if err != nil {
		t.Fatal(err)
	}
	tw.Close()
	if st.Apps != 2 || st.Files != 2 || len(st.Failed) != 1 || st.Failed[0] != "down" || len(st.Left) != 1 {
		t.Errorf("%+v", st)
	}
	var names []string
	tr := tar.NewReader(&out)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	want := "app-data/,app-data/acme/,app-data/acme/f,app-data/acme.owners,app-data/blog/,app-data/blog/f,app-data/blog.owners"
	if strings.Join(names, ",") != want {
		t.Errorf("got %s", strings.Join(names, ","))
	}
}
