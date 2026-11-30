// Package appimage hands the image of an app (#142) from the build
// service to the app service.
//
// The two services never share a folder: the build service keeps the
// finished image as an OCI archive (as `podman save --format oci-archive`
// writes it), the panel streams it from one socket to the other (HandOver),
// and the app service checks it as it arrives (Copy) before its runtime
// loads it. The archive is untrusted for the app service: a build runs
// code nobody reviewed and could have replaced the archive, so Copy
// accepts only the plain layout podman writes, checks the SHA-256 of every
// file against its name (and unpacks it into a folder for Podman to load,
// Unpack), and allows only one image with a bounded number
// of layers in a bounded size. What the layers contain is unpacked by the
// app service's rootless runtime into its quota-limited images area.
package appimage

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Limits of an archive.
type Limits struct {
	// MaxBytes bounds the archive as it arrives.
	MaxBytes int64
	// MaxLayers bounds the layers of the image.
	MaxLayers int
	// Architecture, when set, is the only one the image may be for
	// (runtime.GOARCH).
	Architecture string
}

// Info describes a checked archive.
type Info struct {
	// ID is the image's ID: the digest of its configuration.
	ID string
	// Bytes is the size of the archive.
	Bytes int64
	// Layers is the number of its layers.
	Layers int
	// Ports are the TCP ports its configuration declares (EXPOSE).
	Ports []int
	// Config is the configuration as the archive holds it (its digest is
	// ID).
	Config []byte
}

// Error is an archive that is refused; the message is for people and
// repeats nothing of the archive but numbers.
type Error struct{ Msg string }

func (e *Error) Error() string { return "the image archive is not valid: " + e.Msg }

func refuse(format string, args ...any) error {
	return &Error{Msg: fmt.Sprintf(format, args...)}
}

// IsInvalid tells whether err is a refused archive.
func IsInvalid(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

// ErrTooLarge: the archive is longer than Limits.MaxBytes.
var ErrTooLarge = errors.New("the image archive is too large")

const (
	maxSmallBlob  = 1 << 20  // a manifest or configuration
	maxSmallTotal = 16 << 20 // all of them together
	maxIndex      = 64 << 10

	mediaManifest = "application/vnd.oci.image.manifest.v1+json"
	mediaConfig   = "application/vnd.oci.image.config.v1+json"
	mediaLayer    = "application/vnd.oci.image.layer.v1.tar"
	mediaLayerGz  = "application/vnd.oci.image.layer.v1.tar+gzip"
	refNameKey    = "org.opencontainers.image.ref.name"
)

var blobRe = regexp.MustCompile(`^blobs/sha256/([0-9a-f]{64})$`)

// Copy reads an OCI archive from r and writes it unchanged to w while it
// checks it. It returns once the archive has been read to its end; when
// the error is not nil, what was written must be thrown away.
func Copy(w io.Writer, r io.Reader, lim Limits) (Info, error) {
	return check(r, lim, w, nil)
}

// Unpack reads an OCI archive from r and writes its files into dst, an
// empty folder, as an OCI image layout (oci-layout, index.json and
// blobs/sha256/…) while it checks it, with the same checks as Copy. Podman
// loads such a folder as it is; an archive it would first unpack into its
// temporary folder, which takes the image's size once more in the images
// area. When the error is not nil, what was written must be thrown away.
func Unpack(dst *os.Root, r io.Reader, lim Limits) (Info, error) {
	for _, d := range []string{"blobs", "blobs/sha256"} {
		if err := dst.Mkdir(d, 0o700); err != nil {
			return Info{}, err
		}
	}
	return check(r, lim, nil, dst)
}

// check reads and checks an archive; it copies the stream to w, or each
// file of it into dst (a name only once it was found to be one an archive
// may have).
func check(r io.Reader, lim Limits, w io.Writer, dst *os.Root) (Info, error) {
	if lim.MaxBytes <= 0 || lim.MaxLayers <= 0 {
		return Info{}, errors.New("appimage: limits are needed")
	}
	counted := &countingReader{r: r, left: lim.MaxBytes}
	var in io.Reader = counted
	if w != nil {
		in = io.TeeReader(counted, w)
	}
	tr := tar.NewReader(in)
	seen := map[string]bool{}
	blobs := map[string]int64{} // digest → size
	small := map[string][]byte{}
	var smallTotal int64
	var index, layout []byte
	entries := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Info{}, readErr(counted, err)
		}
		entries++
		if entries > lim.MaxLayers+8 {
			return Info{}, refuse("it holds more files than an image with %d layers", lim.MaxLayers)
		}
		if sparse(h) {
			return Info{}, refuse("it holds a sparse file")
		}
		name := strings.TrimSuffix(h.Name, "/")
		if seen[name] {
			return Info{}, refuse("a name is there twice")
		}
		seen[name] = true
		switch {
		case name == "blobs" || name == "blobs/sha256":
			if h.Typeflag != tar.TypeDir {
				return Info{}, refuse("%s is not a folder", name)
			}
			continue
		case h.Typeflag != tar.TypeReg:
			return Info{}, refuse("it holds something that is not a plain file or folder")
		case h.Size < 0:
			return Info{}, refuse("a file has a negative size")
		}
		switch m := blobRe.FindStringSubmatch(name); {
		case name == "oci-layout":
			if layout, err = readSmall(tr, 1<<10); err != nil {
				return Info{}, readErr(counted, err)
			}
			if err := writeFile(dst, name, layout); err != nil {
				return Info{}, err
			}
		case name == "index.json":
			if index, err = readSmall(tr, maxIndex); err != nil {
				return Info{}, readErr(counted, err)
			}
			if err := writeFile(dst, name, index); err != nil {
				return Info{}, err
			}
		case m != nil:
			sum := sha256.New()
			var keep *bytes.Buffer
			if h.Size <= maxSmallBlob && smallTotal+h.Size <= maxSmallTotal {
				keep = &bytes.Buffer{}
				smallTotal += h.Size
			}
			var f *os.File
			if dst != nil {
				if f, err = dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
					return Info{}, err
				}
			}
			err := hashTo(sum, keep, f, tr)
			if f != nil {
				if cerr := f.Close(); err == nil {
					err = cerr
				}
			}
			if err != nil {
				return Info{}, readErr(counted, err)
			}
			if hex.EncodeToString(sum.Sum(nil)) != m[1] {
				return Info{}, refuse("the content of a file does not match its name")
			}
			blobs["sha256:"+m[1]] = h.Size
			if keep != nil {
				small["sha256:"+m[1]] = keep.Bytes()
			}
		default:
			return Info{}, refuse("it holds a file an image archive does not have")
		}
	}
	// The rest of the stream (the archive's padding) is read too, so it is
	// counted and written as it came.
	if _, err := io.Copy(io.Discard, in); err != nil {
		return Info{}, readErr(counted, err)
	}
	info, err := checkImage(layout, index, blobs, small, lim)
	if err != nil {
		return Info{}, err
	}
	info.Bytes = lim.MaxBytes - counted.left
	return info, nil
}

// writeFile writes a small file of the archive into dst, when there is one.
func writeFile(dst *os.Root, name string, data []byte) error {
	if dst == nil {
		return nil
	}
	f, err := dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func checkImage(layout, index []byte, blobs map[string]int64, small map[string][]byte, lim Limits) (Info, error) {
	var lay struct {
		Version string `json:"imageLayoutVersion"`
	}
	if layout == nil || json.Unmarshal(layout, &lay) != nil || lay.Version != "1.0.0" {
		return Info{}, refuse("the OCI layout file is missing or not version 1.0.0")
	}
	type descriptor struct {
		MediaType   string            `json:"mediaType"`
		Digest      string            `json:"digest"`
		Size        int64             `json:"size"`
		Annotations map[string]string `json:"annotations"`
		// URLs would make the loader fetch a blob from elsewhere
		// before it reads the file: refused (urlsIn).
		URLs []string `json:"urls"`
	}
	var idx struct {
		SchemaVersion int          `json:"schemaVersion"`
		Manifests     []descriptor `json:"manifests"`
	}
	if index == nil || json.Unmarshal(index, &idx) != nil || idx.SchemaVersion != 2 {
		return Info{}, refuse("the index is missing or not readable")
	}
	if len(idx.Manifests) != 1 {
		return Info{}, refuse("it must hold exactly one image, it holds %d", len(idx.Manifests))
	}
	md := idx.Manifests[0]
	if md.MediaType != mediaManifest {
		return Info{}, refuse("the image is not an OCI image")
	}
	raw, ok := small[md.Digest]
	if !ok || blobs[md.Digest] != md.Size {
		return Info{}, refuse("the manifest of the image is missing")
	}
	var man struct {
		SchemaVersion int          `json:"schemaVersion"`
		MediaType     string       `json:"mediaType"`
		Config        descriptor   `json:"config"`
		Layers        []descriptor `json:"layers"`
	}
	if json.Unmarshal(raw, &man) != nil || man.SchemaVersion != 2 || (man.MediaType != "" && man.MediaType != mediaManifest) {
		return Info{}, refuse("the manifest of the image is not readable")
	}
	if man.Config.MediaType != mediaConfig {
		return Info{}, refuse("the configuration of the image is not an OCI configuration")
	}
	cfgRaw, ok := small[man.Config.Digest]
	if !ok || blobs[man.Config.Digest] != man.Config.Size {
		return Info{}, refuse("the configuration of the image is missing")
	}
	if len(man.Layers) == 0 || len(man.Layers) > lim.MaxLayers {
		return Info{}, refuse("the image must have between 1 and %d layers, it has %d", lim.MaxLayers, len(man.Layers))
	}
	used := map[string]bool{md.Digest: true, man.Config.Digest: true}
	for _, l := range man.Layers {
		// Only plain tar streams, so the archive's size is what the
		// layers unpack to (the build service writes them so, Uncompress).
		if l.MediaType != mediaLayer {
			return Info{}, refuse("a layer of the image is compressed or of a kind that is not accepted")
		}
		if size, ok := blobs[l.Digest]; !ok || size != l.Size {
			return Info{}, refuse("a layer of the image is missing")
		}
		used[l.Digest] = true
	}
	for d := range blobs {
		if !used[d] {
			return Info{}, refuse("it holds a file the image does not use")
		}
	}
	// No descriptor may name places to fetch it from: the loader would ask
	// them before it reads the checked file.
	for _, d := range append([]descriptor{md, man.Config}, man.Layers...) {
		if len(d.URLs) > 0 {
			return Info{}, refuse("the image names places to fetch its parts from; only images whose parts are all in the archive are accepted")
		}
	}
	for k, v := range md.Annotations {
		if k != refNameKey || v != man.Config.Digest {
			return Info{}, refuse("the image carries a name; only images without one are accepted")
		}
	}
	var cfg struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Config       struct {
			ExposedPorts map[string]struct{} `json:"ExposedPorts"`
		} `json:"config"`
		RootFS struct {
			Type    string   `json:"type"`
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if json.Unmarshal(cfgRaw, &cfg) != nil {
		return Info{}, refuse("the configuration of the image is not readable")
	}
	switch {
	case cfg.OS != "linux":
		return Info{}, refuse("the image is not for Linux")
	case lim.Architecture != "" && cfg.Architecture != lim.Architecture:
		return Info{}, refuse("the image is for another processor type than this server's")
	case cfg.RootFS.Type != "layers" || len(cfg.RootFS.DiffIDs) != len(man.Layers):
		return Info{}, refuse("the layers of the image do not match its configuration")
	}
	for i, l := range man.Layers {
		if l.Digest != cfg.RootFS.DiffIDs[i] {
			return Info{}, refuse("the layers of the image do not match its configuration")
		}
	}
	info := Info{ID: man.Config.Digest, Layers: len(man.Layers), Config: cfgRaw}
	for p := range cfg.Config.ExposedPorts {
		num, proto, _ := strings.Cut(p, "/")
		n, err := strconv.Atoi(num)
		if err == nil && n > 0 && n < 65536 && (proto == "" || proto == "tcp") {
			info.Ports = append(info.Ports, n)
		}
	}
	slices.Sort(info.Ports)
	info.Ports = slices.Compact(info.Ports)
	return info, nil
}

func hashTo(h hash.Hash, keep *bytes.Buffer, f *os.File, r io.Reader) error {
	ws := []io.Writer{h}
	if keep != nil {
		ws = append(ws, keep)
	}
	if f != nil {
		ws = append(ws, f)
	}
	_, err := io.Copy(io.MultiWriter(ws...), r)
	return err
}

func readSmall(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, refuse("a file of the image's description is too large")
	}
	return data, nil
}

func readErr(c *countingReader, err error) error {
	if c.over {
		return ErrTooLarge
	}
	var e *Error
	if errors.As(err, &e) {
		return err
	}
	if errors.Is(err, tar.ErrHeader) || errors.Is(err, io.ErrUnexpectedEOF) || strings.HasPrefix(err.Error(), "archive/tar") {
		return refuse("it is not a complete tar archive")
	}
	return err
}

// countingReader fails once more than left bytes were read.
type countingReader struct {
	r    io.Reader
	left int64
	over bool
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		var one [1]byte
		if n, _ := c.r.Read(one[:]); n > 0 {
			c.over = true
			return 0, ErrTooLarge
		}
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	if int64(n) > c.left {
		c.over = true
		return 0, ErrTooLarge
	}
	c.left -= int64(n)
	return n, err
}

// sparse tells whether a tar entry is a sparse file (GNU or PAX style):
// its size in the archive is not what it unpacks to, and Podman writes
// none.
func sparse(h *tar.Header) bool {
	if h.Typeflag == tar.TypeGNUSparse {
		return true
	}
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// ociImage is an image configuration as the OCI image specification (1.1)
// describes it: the fields a configuration in Docker's format is reduced
// to when an image is saved as an OCI archive.
type ociImage struct {
	Created      *json.RawMessage `json:"created,omitempty"`
	Author       string           `json:"author,omitempty"`
	Architecture string           `json:"architecture"`
	OS           string           `json:"os"`
	OSVersion    string           `json:"os.version,omitempty"`
	OSFeatures   []string         `json:"os.features,omitempty"`
	Variant      string           `json:"variant,omitempty"`
	Config       struct {
		User         string              `json:"User,omitempty"`
		ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
		Env          []string            `json:"Env,omitempty"`
		Entrypoint   []string            `json:"Entrypoint,omitempty"`
		Cmd          []string            `json:"Cmd,omitempty"`
		Volumes      map[string]struct{} `json:"Volumes,omitempty"`
		WorkingDir   string              `json:"WorkingDir,omitempty"`
		Labels       map[string]string   `json:"Labels,omitempty"`
		StopSignal   string              `json:"StopSignal,omitempty"`
		ArgsEscaped  bool                `json:"ArgsEscaped,omitempty"`
	} `json:"config,omitempty"`
	RootFS struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
	History []struct {
		Created    *json.RawMessage `json:"created,omitempty"`
		CreatedBy  string           `json:"created_by,omitempty"`
		Author     string           `json:"author,omitempty"`
		Comment    string           `json:"comment,omitempty"`
		EmptyLayer bool             `json:"empty_layer,omitempty"`
	} `json:"history,omitempty"`
}

// SameConfig tells whether the configuration of a checked archive (Info's
// Config) is built, the configuration the runtime holds for the image (in
// Docker's format, or already OCI's), as saving it for an archive writes
// it: the same layers (their diff IDs), the same settings for running it
// and the same history, with only what the OCI format has no place for
// left out. An image in Docker's format gets another ID in the archive,
// since its configuration is written anew; that is the only difference
// this allows. The archive's configuration may hold nothing the OCI format
// does not describe.
func SameConfig(archive, built []byte) bool {
	var a, b ociImage
	dec := json.NewDecoder(bytes.NewReader(archive))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil || dec.More() || json.Unmarshal(built, &b) != nil {
		return false
	}
	// Times are compared as the instants they name.
	if !sameTime(a.Created, b.Created) || len(a.History) != len(b.History) {
		return false
	}
	a.Created, b.Created = nil, nil
	for i := range a.History {
		if !sameTime(a.History[i].Created, b.History[i].Created) {
			return false
		}
		a.History[i].Created, b.History[i].Created = nil, nil
	}
	ra, err1 := json.Marshal(a)
	rb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ra, rb)
}

func sameTime(a, b *json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var ta, tb time.Time
	if json.Unmarshal(*a, &ta) != nil || json.Unmarshal(*b, &tb) != nil {
		return false
	}
	return ta.Equal(tb)
}
