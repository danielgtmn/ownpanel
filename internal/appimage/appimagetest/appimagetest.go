// Package appimagetest makes OCI image archives for tests, laid out as
// `podman save --format oci-archive` writes them.
package appimagetest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"runtime"
)

// Image describes the archive to make. The zero value is a valid image of
// one layer for this machine's processor type.
type Image struct {
	// Layers are the layers' contents (tar streams; any bytes do).
	Layers [][]byte
	// Ports are declared with EXPOSE.
	Ports []int
	// Architecture defaults to runtime.GOARCH.
	Architecture string
	// Gzip compresses the layers, as Podman writes them.
	Gzip bool
	// DiffIDs, when set, replace the layers' digests in the configuration.
	DiffIDs []string
	// Mutate changes the files (name → content) before they are packed;
	// Extra adds raw tar entries after them.
	Mutate func(files map[string][]byte, order *[]string)
	Extra  func(tw *tar.Writer)
}

func digest(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func config(arch string, ports map[string]struct{}, diffs []string) map[string]any {
	return map[string]any{
		"created": "2026-01-02T03:04:05Z",
		"os":      "linux", "architecture": arch,
		"config":  map[string]any{"ExposedPorts": ports, "Env": []string{"PATH=/bin"}, "Cmd": []string{"/bin/acme"}},
		"rootfs":  map[string]any{"type": "layers", "diff_ids": diffs},
		"history": []map[string]any{{"created": "2026-01-02T03:04:05Z", "created_by": "ADD acme /"}},
	}
}

// DockerConfig returns the configuration of the image Archive(img) holds
// as the runtime keeps it for an image in Docker's format, and its ID:
// with the fields only Docker's format has, written differently. Saving
// such an image as an OCI archive writes the configuration Archive holds,
// under another ID.
func DockerConfig(img Image) ([]byte, string) {
	if len(img.Layers) == 0 {
		img.Layers = [][]byte{[]byte("layer of acme")}
	}
	if img.Architecture == "" {
		img.Architecture = runtime.GOARCH
	}
	diffs := img.DiffIDs
	if diffs == nil {
		for _, l := range img.Layers {
			diffs = append(diffs, digest(l))
		}
	}
	ports := map[string]struct{}{}
	for _, p := range img.Ports {
		ports[fmt.Sprintf("%d/tcp", p)] = struct{}{}
	}
	c := config(img.Architecture, ports, diffs)
	c["created"] = "2026-01-02T04:04:05.000+01:00"
	c["docker_version"] = "27.0.0"
	c["container"] = "0123abcd"
	c["container_config"] = map[string]any{"Hostname": "0123abcd", "Cmd": []string{"/bin/sh"}}
	inner := c["config"].(map[string]any)
	inner["Hostname"], inner["AttachStdout"], inner["Volumes"], inner["OnBuild"] = "", false, nil, nil
	data, _ := json.MarshalIndent(c, "", "   ")
	return data, digest(data)
}

// Archive returns the archive and the image's ID.
func Archive(img Image) ([]byte, string) {
	if len(img.Layers) == 0 {
		img.Layers = [][]byte{[]byte("layer of acme")}
	}
	if img.Architecture == "" {
		img.Architecture = runtime.GOARCH
	}
	files := map[string][]byte{}
	var order []string
	add := func(data []byte) string {
		d := digest(data)
		name := "blobs/sha256/" + d[len("sha256:"):]
		if _, ok := files[name]; !ok {
			order = append(order, name)
		}
		files[name] = data
		return d
	}
	var layers []map[string]any
	var diffs []string
	for _, l := range img.Layers {
		diffs = append(diffs, digest(l))
		media := "application/vnd.oci.image.layer.v1.tar"
		if img.Gzip {
			var z bytes.Buffer
			zw := gzip.NewWriter(&z)
			zw.Write(l)
			zw.Close()
			l = z.Bytes()
			media += "+gzip"
		}
		d := add(l)
		layers = append(layers, map[string]any{"mediaType": media, "digest": d, "size": len(l)})
	}
	if img.DiffIDs != nil {
		diffs = img.DiffIDs
	}
	ports := map[string]struct{}{}
	for _, p := range img.Ports {
		ports[fmt.Sprintf("%d/tcp", p)] = struct{}{}
	}
	cfg, _ := json.Marshal(config(img.Architecture, ports, diffs))
	cd := add(cfg)
	man, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": cd, "size": len(cfg)},
		"layers": layers,
	})
	md := add(man)
	index, _ := json.Marshal(map[string]any{"schemaVersion": 2, "manifests": []map[string]any{{
		"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": md, "size": len(man),
		"annotations": map[string]string{"org.opencontainers.image.ref.name": cd},
	}}})
	files["index.json"] = index
	files["oci-layout"] = []byte(`{"imageLayoutVersion": "1.0.0"}`)
	order = append(order, "oci-layout", "index.json")
	if img.Mutate != nil {
		img.Mutate(files, &order)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, d := range []string{"blobs/", "blobs/sha256/"} {
		tw.WriteHeader(&tar.Header{Name: d, Typeflag: tar.TypeDir, Mode: 0o755})
	}
	for _, name := range order {
		data, ok := files[name]
		if !ok {
			continue
		}
		tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(data))})
		tw.Write(data)
	}
	if img.Extra != nil {
		img.Extra(tw)
	}
	tw.Close()
	return buf.Bytes(), cd
}
