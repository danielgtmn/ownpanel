// Package appdata reads and writes the data of an app (#147) as a tar
// stream (see apps.PathData for the format) and checks such streams.
//
// The data belongs to the app: it runs code nobody reviewed, and anything
// may be in its folder: links pointing anywhere, hard links, pipes,
// sockets, millions of files, names of any bytes. So Pack and Unpack run
// with no more rights than the app user (inside its user namespace,
// through `ownpaneld app-data`, never as root), they open every entry
// relative to an open folder without following a link, and they check what
// they opened is what they looked at. Check is for whoever takes a stream
// (the backup, a restore): it lets through only what the format allows.
package appdata

import (
	"archive/tar"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// Limits of a stream.
const (
	// MaxEntries bounds the entries of one app's data.
	MaxEntries = 10_000_000
	// MaxPath bounds a path below the app's folder (the backup format's
	// limit is 64 KiB for the whole name).
	MaxPath = 16 << 10
	// MaxLink bounds the target of a link.
	MaxLink = 4096
	// MaxOwnersBytes bounds the owners file.
	MaxOwnersBytes = 256 << 20
	// IDs is how many user and group ids an app has.
	IDs = 65536
)

// PAXSkipped is the record with which a stream reports an entry it could
// not write (the same as internal/backup/repo.PAXSkipped, checked by a
// test there): a header with it and no content stands for that entry;
// right after a regular file of the same name it withdraws that file.
const PAXSkipped = "OWNPANEL.skipped"

// Reasons an entry was left out.
const (
	SkipSpecial = "special file"
	SkipChanged = "changed while it was read"
	SkipUnread  = "could not be read"
	SkipGone    = "disappeared"
	SkipLong    = "name too long"
)

// Owner is the owner of one entry, as the app sees it.
type Owner struct {
	UID, GID int
	Path     string
}

// EscapePath escapes a path for the owners file.
func EscapePath(p string) string {
	if !strings.ContainsAny(p, "\\\n") {
		return p
	}
	return strings.NewReplacer("\\", "\\\\", "\n", "\\n").Replace(p)
}

// UnescapePath undoes EscapePath; false for a malformed path.
func UnescapePath(p string) (string, bool) {
	if !strings.Contains(p, "\\") {
		return p, true
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] != '\\' {
			b.WriteByte(p[i])
			continue
		}
		if i+1 >= len(p) {
			return "", false
		}
		i++
		switch p[i] {
		case '\\':
			b.WriteByte('\\')
		case 'n':
			b.WriteByte('\n')
		default:
			return "", false
		}
	}
	return b.String(), true
}

// FormatOwners writes the owners file.
func FormatOwners(list []Owner) []byte {
	var b bytes.Buffer
	for _, o := range list {
		fmt.Fprintf(&b, "%d %d %s\n", o.UID, o.GID, EscapePath(o.Path))
	}
	return b.Bytes()
}

// ParseOwners reads an owners file; every line must be valid.
func ParseOwners(data []byte) ([]Owner, error) {
	var out []Owner
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), MaxPath*2+64)
	for n := 1; sc.Scan(); n++ {
		f := strings.SplitN(sc.Text(), " ", 3)
		if len(f) != 3 {
			return nil, fmt.Errorf("line %d of the owners is not valid", n)
		}
		uid, err1 := strconv.Atoi(f[0])
		gid, err2 := strconv.Atoi(f[1])
		p, ok := UnescapePath(f[2])
		if err1 != nil || err2 != nil || !ok || uid < 0 || uid >= IDs || gid < 0 || gid >= IDs || !ValidRel(p) {
			return nil, fmt.Errorf("line %d of the owners is not valid", n)
		}
		out = append(out, Owner{UID: uid, GID: gid, Path: p})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("the owners are not readable: %v", err)
	}
	return out, nil
}

// ValidRel tells whether p is a clean relative path below the app's
// folder: no "..", ".", empty or absolute parts, no zero byte.
func ValidRel(p string) bool {
	if p == "" || len(p) > MaxPath || strings.ContainsRune(p, 0) || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 255 {
			return false
		}
	}
	return true
}

// Top is the folder of app in a stream ("app-data/<app>").
func Top(app string) string { return apps.DataPrefix + "/" + app }

// Stats is what a checked stream held.
type Stats struct {
	Entries, Files, Bytes, Skipped int64
}

// Check reads the data stream of the app from (as Pack writes it) and
// writes what it allows to tw under the folder of the app to (from and to
// may differ: data restored into another app). It lets through folders,
// regular files and links with clean names below the folder, the owners
// file as the last entry, and, with keepSkipped, the reports of entries
// that were left out (else they are dropped, and a file one of them
// withdraws stays as it was copied). Owners, times and modes are taken
// over; names of users and groups are not. A stream without its owners
// file at the end, or with anything else, fails. Nothing after the owners
// file is read.
func Check(r io.Reader, tw *tar.Writer, from, to string, keepSkipped bool) (Stats, error) {
	return CheckTar(tar.NewReader(r), nil, tw, from, to, keepSkipped)
}

// CheckTar is Check on a tar stream that is read already: first, if not
// nil, is the entry just read (the app's folder, with tr at its content).
func CheckTar(tr *tar.Reader, first *tar.Header, tw *tar.Writer, from, to string, keepSkipped bool) (Stats, error) {
	var st Stats
	if !apps.ValidApp(from) || !apps.ValidApp(to) {
		return st, errors.New("not an app name")
	}
	top, ownersName := Top(from)+"/", apps.DataOwnersName(from)
	seenTop := false
	for {
		hdr, err := first, error(nil)
		first = nil
		if hdr == nil {
			hdr, err = tr.Next()
		}
		if err == io.EOF {
			return st, errors.New("the data of the app ended before it was complete")
		}
		if err != nil {
			return st, fmt.Errorf("the data of the app is not readable: %v", err)
		}
		st.Entries++
		if st.Entries > MaxEntries+2 {
			return st, fmt.Errorf("the data of the app has more than %d entries", MaxEntries)
		}
		if hdr.Name == ownersName && hdr.Typeflag == tar.TypeReg {
			if !seenTop {
				return st, errors.New("the data of the app has no folder")
			}
			if hdr.Size < 0 || hdr.Size > MaxOwnersBytes {
				return st, errors.New("the owners of the data are too large")
			}
			data, err := io.ReadAll(io.LimitReader(tr, hdr.Size))
			if err != nil || int64(len(data)) != hdr.Size {
				return st, errors.New("the owners of the data are not readable")
			}
			if _, err := ParseOwners(data); err != nil {
				return st, err
			}
			out := &tar.Header{Name: apps.DataOwnersName(to), Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(data)), ModTime: hdr.ModTime, Format: tar.FormatPAX}
			if err := tw.WriteHeader(out); err != nil {
				return st, err
			}
			_, err = tw.Write(data)
			return st, err
		}
		var rel string
		switch {
		case hdr.Name == top && hdr.Typeflag == tar.TypeDir && !seenTop:
			seenTop = true
		case strings.HasPrefix(hdr.Name, top) && seenTop:
			rel = strings.TrimSuffix(strings.TrimPrefix(hdr.Name, top), "/")
			if !ValidRel(rel) || (strings.HasSuffix(hdr.Name, "/") && hdr.Typeflag != tar.TypeDir) {
				return st, fmt.Errorf("the data of the app holds an entry with a name that is not allowed")
			}
		default:
			return st, fmt.Errorf("the data of the app holds an entry outside its folder")
		}
		name := Top(to) + "/"
		if rel != "" {
			name += rel
		}
		out := &tar.Header{Name: name, Mode: hdr.Mode & 0o7777, ModTime: hdr.ModTime, Uid: hdr.Uid, Gid: hdr.Gid, Format: tar.FormatPAX}
		if hdr.Uid < 0 || hdr.Uid >= IDs || hdr.Gid < 0 || hdr.Gid >= IDs {
			out.Uid, out.Gid = 0, 0
		}
		if reason, ok := hdr.PAXRecords[PAXSkipped]; ok {
			if hdr.Size != 0 || rel == "" {
				return st, errors.New("the data of the app holds a report that is not valid")
			}
			st.Skipped++
			if !keepSkipped {
				continue
			}
			out = &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Format: tar.FormatPAX,
				PAXRecords: map[string]string{PAXSkipped: cleanReason(reason)}}
			if err := tw.WriteHeader(out); err != nil {
				return st, err
			}
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			out.Typeflag = tar.TypeDir
			if !strings.HasSuffix(out.Name, "/") {
				out.Name += "/"
			}
			if err := tw.WriteHeader(out); err != nil {
				return st, err
			}
		case tar.TypeReg:
			if hdr.Size < 0 {
				return st, errors.New("the data of the app holds a file of a size that is not valid")
			}
			out.Typeflag, out.Size = tar.TypeReg, hdr.Size
			if err := tw.WriteHeader(out); err != nil {
				return st, err
			}
			n, err := io.Copy(tw, tr)
			if err != nil {
				return st, fmt.Errorf("the data of the app is not readable: %v", err)
			}
			if n != hdr.Size {
				return st, errors.New("the data of the app ended inside a file")
			}
			st.Files++
			st.Bytes += n
		case tar.TypeSymlink:
			if hdr.Linkname == "" || len(hdr.Linkname) > MaxLink || strings.ContainsRune(hdr.Linkname, 0) {
				return st, errors.New("the data of the app holds a link that is not valid")
			}
			out.Typeflag, out.Linkname = tar.TypeSymlink, hdr.Linkname
			if err := tw.WriteHeader(out); err != nil {
				return st, err
			}
		default:
			return st, errors.New("the data of the app holds an entry of a kind it cannot hold")
		}
	}
}

// cleanReason keeps a report short and plain.
func cleanReason(s string) string {
	switch s {
	case SkipSpecial, SkipChanged, SkipUnread, SkipGone, SkipLong:
		return s
	}
	return SkipUnread
}

// header is the tar header of an entry below the folder (rel "" is the
// folder itself).
func header(app, rel string) string {
	if rel == "" {
		return Top(app) + "/"
	}
	return path.Join(Top(app), rel)
}

// writeSkipped reports an entry that was left out.
func writeSkipped(tw *tar.Writer, app, rel, reason string) error {
	return tw.WriteHeader(&tar.Header{Name: header(app, rel), Typeflag: tar.TypeReg, Mode: 0o600, Format: tar.FormatPAX,
		PAXRecords: map[string]string{PAXSkipped: reason}})
}
