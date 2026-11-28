package appimage

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
)

// Uncompress rewrites an OCI archive as Podman writes it (layers
// compressed with gzip) into one whose layers are plain tar streams, the
// only kind the app service accepts: an archive's size is then the size of
// what its layers unpack to, so the archive's limit bounds that too. Each
// layer must unpack to the digest the image's configuration names for it
// (its diff ID), which becomes its new name; the configuration, and so the
// image's ID, stay the same. The index names no image. src is read twice
// (it is the build service's own file); at most lim.MaxBytes are written.
func Uncompress(dst io.Writer, src io.ReaderAt, size int64, lim Limits) (Info, error) {
	type entry struct{ off, size int64 }
	entries := map[string]entry{}
	cr := &offsetReader{r: io.NewSectionReader(src, 0, size)}
	tr := tar.NewReader(cr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Info{}, refuse("it is not a complete tar archive")
		}
		if sparse(h) {
			return Info{}, refuse("it holds a sparse file")
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if len(entries) >= lim.MaxLayers+8 {
			return Info{}, refuse("it holds more files than an image with %d layers", lim.MaxLayers)
		}
		entries[h.Name] = entry{cr.n, h.Size}
	}
	// The index, the manifest and the configuration are read where they
	// are, each at most 1 MB.
	read := func(name string) ([]byte, bool) {
		e, ok := entries[name]
		if !ok || e.size > maxSmallBlob {
			return nil, false
		}
		data, err := io.ReadAll(io.NewSectionReader(src, e.off, e.size))
		return data, err == nil && int64(len(data)) == e.size
	}
	blob := func(d string) ([]byte, bool) {
		if !digestRe.MatchString(d) {
			return nil, false
		}
		return read("blobs/sha256/" + strings.TrimPrefix(d, "sha256:"))
	}
	indexRaw, _ := read("index.json")
	var idx struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if json.Unmarshal(indexRaw, &idx) != nil || len(idx.Manifests) != 1 {
		return Info{}, refuse("it must hold exactly one image")
	}
	manRaw, ok := blob(idx.Manifests[0].Digest)
	if !ok {
		return Info{}, refuse("the manifest of the image is missing")
	}
	var man struct {
		Config struct {
			Digest string `json:"digest"`
			Size   int64  `json:"size"`
		} `json:"config"`
		Layers []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
		} `json:"layers"`
	}
	if json.Unmarshal(manRaw, &man) != nil || len(man.Layers) == 0 || len(man.Layers) > lim.MaxLayers {
		return Info{}, refuse("the manifest of the image is not readable")
	}
	cfgRaw, ok := blob(man.Config.Digest)
	if !ok {
		return Info{}, refuse("the configuration of the image is missing")
	}
	var cfg struct {
		RootFS struct {
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if json.Unmarshal(cfgRaw, &cfg) != nil || len(cfg.RootFS.DiffIDs) != len(man.Layers) {
		return Info{}, refuse("the layers of the image do not match its configuration")
	}

	// Each layer as a plain stream: its size, checked against its diff ID.
	for _, d := range cfg.RootFS.DiffIDs {
		if !digestRe.MatchString(d) {
			return Info{}, refuse("the layers of the image do not match its configuration")
		}
	}
	open := func(i int) (io.Reader, error) {
		if !digestRe.MatchString(man.Layers[i].Digest) {
			return nil, refuse("a layer of the image is missing")
		}
		e, ok := entries["blobs/sha256/"+strings.TrimPrefix(man.Layers[i].Digest, "sha256:")]
		if !ok {
			return nil, refuse("a layer of the image is missing")
		}
		r := io.Reader(io.NewSectionReader(src, e.off, e.size))
		switch man.Layers[i].MediaType {
		case mediaLayer:
			return r, nil
		case mediaLayerGz:
			return gzip.NewReader(r)
		}
		return nil, refuse("a layer of the image is of a kind that is not accepted")
	}
	budget := lim.MaxBytes
	sizes := make([]int64, len(man.Layers))
	for i := range man.Layers {
		r, err := open(i)
		if err != nil {
			return Info{}, err
		}
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(r, budget+1))
		if err != nil {
			return Info{}, refuse("a layer of the image cannot be unpacked")
		}
		if budget -= n; budget < 0 {
			return Info{}, ErrTooLarge
		}
		if "sha256:"+hex.EncodeToString(h.Sum(nil)) != cfg.RootFS.DiffIDs[i] {
			return Info{}, refuse("a layer of the image does not match its configuration")
		}
		sizes[i] = n
	}

	// The new manifest and index.
	type desc struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Size      int64  `json:"size"`
	}
	newMan := struct {
		SchemaVersion int    `json:"schemaVersion"`
		MediaType     string `json:"mediaType"`
		Config        desc   `json:"config"`
		Layers        []desc `json:"layers"`
	}{2, mediaManifest, desc{mediaConfig, man.Config.Digest, int64(len(cfgRaw))}, nil}
	for i := range man.Layers {
		newMan.Layers = append(newMan.Layers, desc{mediaLayer, cfg.RootFS.DiffIDs[i], sizes[i]})
	}
	manOut, _ := json.Marshal(newMan)
	manSum := sha256.Sum256(manOut)
	manDigest := "sha256:" + hex.EncodeToString(manSum[:])
	index, _ := json.Marshal(map[string]any{"schemaVersion": 2, "manifests": []desc{{mediaManifest, manDigest, int64(len(manOut))}}})

	cw := &countingWriter{w: dst}
	tw := tar.NewWriter(cw)
	file := func(name string, size int64, body io.Reader) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: size}); err != nil {
			return err
		}
		n, err := io.Copy(tw, body)
		if err == nil && n != size {
			err = errors.New("a layer changed while it was written")
		}
		return err
	}
	for _, d := range []string{"blobs/", "blobs/sha256/"} {
		if err := tw.WriteHeader(&tar.Header{Name: d, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			return Info{}, err
		}
	}
	written := map[string]bool{}
	for i := range man.Layers {
		name := "blobs/sha256/" + strings.TrimPrefix(cfg.RootFS.DiffIDs[i], "sha256:")
		if written[name] {
			continue // the same layer twice
		}
		written[name] = true
		r, err := open(i)
		if err != nil {
			return Info{}, err
		}
		if err := file(name, sizes[i], io.LimitReader(r, sizes[i])); err != nil {
			return Info{}, err
		}
	}
	for _, f := range []struct {
		name string
		data []byte
	}{
		{"blobs/sha256/" + strings.TrimPrefix(man.Config.Digest, "sha256:"), cfgRaw},
		{"blobs/sha256/" + hex.EncodeToString(manSum[:]), manOut},
		{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)},
		{"index.json", index},
	} {
		if err := file(f.name, int64(len(f.data)), strings.NewReader(string(f.data))); err != nil {
			return Info{}, err
		}
	}
	if err := tw.Close(); err != nil {
		return Info{}, err
	}
	if cw.n > lim.MaxBytes {
		return Info{}, ErrTooLarge
	}
	return Info{ID: man.Config.Digest, Bytes: cw.n, Layers: len(man.Layers)}, nil
}

type offsetReader struct {
	r io.Reader
	n int64
}

func (o *offsetReader) Read(p []byte) (int, error) {
	n, err := o.r.Read(p)
	o.n += int64(n)
	return n, err
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
