// Package deploy manages the files of a site as immutable releases.
//
// Layout per site:
//
//	<base>/<site>/releases/<release-id>/   extracted archive, never modified
//	<base>/<site>/current                  symlink to the active release
//	<base>/<site>/pending/<release-id>     empty marker: published without
//	                                       ever having been made live
//	<base>/<site>/tags/<release-id>        a tag (e.g. the preview of a pull
//	                                       request), while it is not live
//	<base>/<site>/restored/<release-id>    the id of the version in a backup
//	                                       this release was restored from
//
// The web server serves "current". Switching releases is one atomic rename of
// a symlink, so a deployment or rollback never exposes a half-written site
// and needs no web server reload.
package deploy

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// KeepReleases is how many of the newest releases are retained per site.
// The live release and the one Rollback would go back to are kept besides,
// so a burst of releases that are not made live cannot push them out.
const KeepReleases = 5

// KeepTagged is how many tagged releases a site keeps besides, at most one
// per tag (the newest). Tagged releases are previews that are not live,
// such as the preview of a pull request: they never count against
// KeepReleases, so many of them cannot push out normal releases, and
// their own cap keeps them from filling the disk.
const KeepTagged = 10

// Limits for one release. Variables so tests can lower them.
var (
	// MaxUnpackedBytes caps the extracted size of one release.
	MaxUnpackedBytes int64 = 1 << 30
	// MaxFiles caps the number of entries in one release.
	MaxFiles = 100_000
)

var ErrNoRelease = errors.New("no such release")

// ErrBadArchive marks problems with the uploaded archive itself (unreadable,
// unsafe entries, too large, empty), as opposed to failures on our side.
var ErrBadArchive = errors.New("bad archive")

// archiveError keeps the human-readable message unchanged while still
// matching ErrBadArchive.
type archiveError struct{ err error }

func (e *archiveError) Error() string        { return e.err.Error() }
func (e *archiveError) Unwrap() error        { return e.err }
func (e *archiveError) Is(target error) bool { return target == ErrBadArchive }

// ErrEmptyArchive is the ErrBadArchive of an archive without any file.
var ErrEmptyArchive = errors.New("archive contains no files")

func badArchive(format string, args ...any) error {
	return &archiveError{fmt.Errorf(format, args...)}
}

// archiveReader marks read errors of the upload as the user's problem (a
// truncated or corrupt stream, an oversized request body), so they are not
// confused with disk errors on the write side.
type archiveReader struct{ r io.Reader }

func (a archiveReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if err != nil && err != io.EOF {
		err = &archiveError{err}
	}
	return n, err
}

// ctxReader stops reading once ctx is done, so a deployment whose request
// went away does not keep unpacking.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// Manager owns the site directories below Base.
type Manager struct {
	Base string

	idMu      sync.Mutex
	lastStamp map[string]string // per site: timestamp of the last ID handed out
}

func (m *Manager) siteDir(site string) string     { return filepath.Join(m.Base, site) }
func (m *Manager) releasesDir(site string) string { return filepath.Join(m.Base, site, "releases") }
func (m *Manager) pendingDir(site string) string  { return filepath.Join(m.Base, site, "pending") }
func (m *Manager) tagsDir(site string) string     { return filepath.Join(m.Base, site, "tags") }
func (m *Manager) restoredDir(site string) string { return filepath.Join(m.Base, site, "restored") }

// Root is the path the web server serves for a site.
func (m *Manager) Root(site string) string { return filepath.Join(m.Base, site, "current") }

// ReleaseDir is the directory of one release, whether it is active or not.
func (m *Manager) ReleaseDir(site, id string) string { return filepath.Join(m.releasesDir(site), id) }

// Current returns the active release ID, or "" if nothing is deployed.
func (m *Manager) Current(site string) string {
	target, err := os.Readlink(m.Root(site))
	if err != nil {
		return ""
	}
	return filepath.Base(target)
}

// Releases lists release IDs, oldest first.
func (m *Manager) Releases(site string) []string {
	entries, err := os.ReadDir(m.releasesDir(site))
	if err != nil {
		return []string{}
	}
	out := []string{}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// Deploy extracts a .zip or .tar.gz archive as a new release and activates it.
// The archive root becomes the web root; a single top-level folder is unwrapped.
// Unpacking stops when ctx is done (reading the upload already fails when
// the request goes away).
func (m *Manager) Deploy(ctx context.Context, site string, archive io.Reader) (string, error) {
	return m.add(ctx, site, archive, addOptions{live: true})
}

// Add extracts an archive as a new release like Deploy, but leaves the live
// release as it is. The new release is marked as pending until it is made
// live with Rollback.
func (m *Manager) Add(ctx context.Context, site string, archive io.Reader) (string, error) {
	return m.add(ctx, site, archive, addOptions{})
}

// AddTagged is Add for a release with a tag (ValidTag). Of the releases
// with the same tag only the newest is kept, and tagged releases have
// their own cap (KeepTagged). The tag goes when the release is made live:
// it is a normal release from then on.
func (m *Manager) AddTagged(ctx context.Context, site string, archive io.Reader, tag string) (string, error) {
	if !ValidTag(tag) {
		return "", fmt.Errorf("%q is not a valid tag", tag)
	}
	return m.add(ctx, site, archive, addOptions{tag: tag})
}

// AddRestored adds a version restored from a backup: tarStream is an
// uncompressed tar stream of the release's files (no folder around them),
// from is the id the version had in the backup. It is untrusted like an
// upload and goes through the same unpacking (only files and folders, names
// checked, limits, everything below the release), but it is taken as it
// is: a single top-level folder is not unwrapped, it was a folder of the
// site. Like Add, the new release is pending; RestoredFrom tells from.
func (m *Manager) AddRestored(ctx context.Context, site string, tarStream io.Reader, from string) (string, error) {
	if !ValidReleaseID(from) {
		return "", fmt.Errorf("%q is not a valid version", from)
	}
	return m.add(ctx, site, tarStream, addOptions{restoredFrom: from})
}

// AppMarker is the only file of a release of a site that runs as an app
// (#143): its image is held by the app service, not here.
const AppMarker = "ownpanel-app-version"

// NewReleaseID hands out the id of a release that is added later
// (AddApp): it sorts after every release of the site so far and is never
// handed out twice.
func (m *Manager) NewReleaseID(site string) (string, error) {
	return m.nextReleaseID(site)
}

// AddApp adds a release of an app site under id (from NewReleaseID) that
// holds nothing but AppMarker. Like Add it is pending (and tagged, with a
// tag); it is made live with Rollback.
func (m *Manager) AddApp(site, id, tag string) error {
	if !ValidReleaseID(id) {
		return fmt.Errorf("%q is not a valid release id", id)
	}
	if tag != "" && !ValidTag(tag) {
		return fmt.Errorf("%q is not a valid tag", tag)
	}
	relDir := m.releasesDir(site)
	if err := os.MkdirAll(relDir, 0o755); err != nil {
		return err
	}
	if m.HasRelease(site, id) {
		return fmt.Errorf("release %s exists already", id)
	}
	tmp := filepath.Join(relDir, ".tmp-"+id)
	_ = os.RemoveAll(tmp)
	if err := os.Mkdir(tmp, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := os.WriteFile(filepath.Join(tmp, AppMarker), []byte("the image of this version is kept by the app service\n"), 0o644); err != nil {
		return err
	}
	if err := m.markPending(site, id); err != nil {
		return err
	}
	if tag != "" {
		if err := m.markTag(site, id, tag); err != nil {
			_ = os.Remove(filepath.Join(m.pendingDir(site), id))
			return err
		}
	}
	if err := os.Rename(tmp, filepath.Join(relDir, id)); err != nil {
		_ = os.Remove(filepath.Join(m.pendingDir(site), id))
		_ = os.Remove(filepath.Join(m.tagsDir(site), id))
		return err
	}
	m.prune(site)
	return nil
}

// IsApp reports whether a release is a version of an app (AddApp): it
// holds AppMarker and nothing else. Uploads like that are refused, so a
// release of files never passes for one (#216).
func (m *Manager) IsApp(site, id string) bool {
	return m.HasRelease(site, id) && onlyAppMarker(m.ReleaseDir(site, id))
}

func onlyAppMarker(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	entries, _ := f.ReadDir(2)
	return len(entries) == 1 && entries[0].Name() == AppMarker && entries[0].Type().IsRegular()
}

// RemoveRelease removes one release that is not live.
func (m *Manager) RemoveRelease(site, id string) error {
	if !m.HasRelease(site, id) {
		return nil
	}
	if id == m.Current(site) {
		return fmt.Errorf("release %s is live", id)
	}
	err := os.RemoveAll(m.ReleaseDir(site, id))
	m.removeStaleMarkers(site)
	return err
}

var releaseIDRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,99}$`)

// ValidReleaseID reports whether id can be the id of a release: letters,
// digits, '.', '_' and '-', not starting with a dot, at most 100
// characters (newReleaseID makes "20060102T150405.000Z-abcdef").
func ValidReleaseID(id string) bool { return releaseIDRe.MatchString(id) }

// ReleaseTime is when a release was made, from its id; zero if the id
// does not tell.
func ReleaseTime(id string) time.Time {
	if len(id) < stampLen {
		return time.Time{}
	}
	t, err := time.Parse("20060102T150405.000Z", id[:stampLen])
	if err != nil {
		return time.Time{}
	}
	return t
}

// RestoredFrom returns the id the release had in the backup it was
// restored from, "" if it was not restored.
func (m *Manager) RestoredFrom(site, id string) string {
	b, err := os.ReadFile(filepath.Join(m.restoredDir(site), id))
	if err != nil || !ValidReleaseID(string(b)) {
		return ""
	}
	return string(b)
}

var tagRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidTag reports whether t can tag a release: lowercase letters, digits
// and hyphens, at most 63 characters.
func ValidTag(t string) bool { return tagRe.MatchString(t) }

// Tag returns the tag of a release, "" if it has none.
func (m *Manager) Tag(site, id string) string {
	b, err := os.ReadFile(filepath.Join(m.tagsDir(site), id))
	if err != nil || !ValidTag(string(b)) {
		return ""
	}
	return string(b)
}

// Tags lists the tags of a site's releases, each once, sorted.
func (m *Manager) Tags(site string) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range m.Releases(site) {
		if t := m.Tag(site, r); t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

// Tagged lists the releases with tag, oldest first.
func (m *Manager) Tagged(site, tag string) []string {
	var out []string
	for _, r := range m.Releases(site) {
		if m.Tag(site, r) == tag {
			out = append(out, r)
		}
	}
	return out
}

// HasRelease reports whether a release of the site exists.
func (m *Manager) HasRelease(site, id string) bool {
	if id == "" || strings.ContainsAny(id, `/\`) || strings.HasPrefix(id, ".") {
		return false
	}
	info, err := os.Lstat(m.ReleaseDir(site, id))
	return err == nil && info.IsDir()
}

// RemoveTagged removes the releases with tag and returns them. The live
// release is never removed (it has no tag any more anyway).
func (m *Manager) RemoveTagged(site, tag string) ([]string, error) {
	if !ValidTag(tag) {
		return nil, fmt.Errorf("%q is not a valid tag", tag)
	}
	cur := m.Current(site)
	var removed []string
	var errs []error
	for _, r := range m.Tagged(site, tag) {
		if r == cur {
			continue
		}
		if err := os.RemoveAll(filepath.Join(m.releasesDir(site), r)); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, r)
	}
	m.removeStaleMarkers(site)
	return removed, errors.Join(errs...)
}

// addOptions say how add puts a release in place.
type addOptions struct {
	// live: make it live at once; otherwise it is pending.
	live bool
	// tag marks it (AddTagged).
	tag string
	// restoredFrom: a plain tar stream restored from a backup (AddRestored).
	restoredFrom string
}

func (m *Manager) add(ctx context.Context, site string, archive io.Reader, o addOptions) (string, error) {
	live, tag := o.live, o.tag
	relDir := m.releasesDir(site)
	if err := os.MkdirAll(relDir, 0o755); err != nil {
		return "", err
	}
	// zip needs random access, so spool the upload to disk first. It lives in
	// the releases directory (same filesystem; Releases() ignores it).
	spool, err := os.CreateTemp(relDir, ".tmp-upload-")
	if err != nil {
		return "", err
	}
	defer os.Remove(spool.Name())
	defer spool.Close()
	src := io.Reader(archiveReader{archive})
	if o.restoredFrom != "" {
		// Uploads are bounded by the request; a restored stream by the
		// most an unpacked release may hold.
		src = &streamLimit{r: src, left: maxTarStream(), err: errTooLarge()}
	}
	if _, err := io.Copy(spool, src); err != nil {
		if errors.Is(err, ErrBadArchive) && o.restoredFrom != "" {
			return "", err
		}
		return "", fmt.Errorf("could not read the upload: %w", err)
	}

	id, err := m.nextReleaseID(site)
	if err != nil {
		return "", err
	}
	tmp := filepath.Join(relDir, ".tmp-"+id)
	if err := os.Mkdir(tmp, 0o755); err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp) // no-op once renamed

	if o.restoredFrom != "" {
		err = extractTar(ctx, tmp, spool)
	} else {
		err = extract(ctx, tmp, spool)
	}
	if err != nil {
		return "", err
	}
	if onlyAppMarker(tmp) {
		// It would pass for a version of an app (IsApp).
		return "", badArchive("the archive holds nothing but a file named %s", AppMarker)
	}
	if !live {
		// The marker exists before the release does, so a release is never
		// seen without it.
		if err := m.markPending(site, id); err != nil {
			return "", err
		}
		if tag != "" {
			if err := m.markTag(site, id, tag); err != nil {
				_ = os.Remove(filepath.Join(m.pendingDir(site), id))
				return "", err
			}
		}
	}
	if o.restoredFrom != "" {
		if err := m.markRestored(site, id, o.restoredFrom); err != nil {
			_ = os.Remove(filepath.Join(m.pendingDir(site), id))
			return "", err
		}
	}
	if err := os.Rename(tmp, filepath.Join(relDir, id)); err != nil {
		_ = os.Remove(filepath.Join(m.pendingDir(site), id))
		_ = os.Remove(filepath.Join(m.tagsDir(site), id))
		_ = os.Remove(filepath.Join(m.restoredDir(site), id))
		return "", err
	}
	if live {
		if err := m.activate(site, id); err != nil {
			return "", err
		}
	}
	m.prune(site)
	return id, nil
}

func (m *Manager) markPending(site, id string) error {
	if err := os.MkdirAll(m.pendingDir(site), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(m.pendingDir(site), id), os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

func (m *Manager) markRestored(site, id, from string) error {
	if err := os.MkdirAll(m.restoredDir(site), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(m.restoredDir(site), id), []byte(from), 0o644)
}

func (m *Manager) markTag(site, id, tag string) error {
	if err := os.MkdirAll(m.tagsDir(site), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(m.tagsDir(site), id), []byte(tag), 0o644)
}

// Pending reports whether a release was published without being made live
// and has not been made live since.
func (m *Manager) Pending(site, id string) bool {
	_, err := os.Lstat(filepath.Join(m.pendingDir(site), id))
	return err == nil
}

// previous is the release Rollback goes back to without an id: the newest
// release older than the live one that is not pending (one that was live
// before, or older releases from before pending markers existed). "" if
// there is none.
func (m *Manager) previous(site string, releases []string) string {
	cur := m.Current(site)
	i := slices.Index(releases, cur)
	for i--; i >= 0; i-- {
		if !m.Pending(site, releases[i]) {
			return releases[i]
		}
	}
	return ""
}

// Previous is the release Rollback goes back to without an id, "" if
// there is none.
func (m *Manager) Previous(site string) string {
	if m.Current(site) == "" {
		return ""
	}
	return m.previous(site, m.Releases(site))
}

// ClearCurrent makes no release live again (a site's first app version
// that could not go live after all); id is the release that was live, which
// is pending again. It does nothing when another release is live.
func (m *Manager) ClearCurrent(site, id string) error {
	if m.Current(site) != id {
		return nil
	}
	if err := m.markPending(site, id); err != nil {
		return err
	}
	if err := os.Remove(m.Root(site)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// RestoreMarkers gives a release that is not live back the markers
// making it live removed (activate): pending and its tag ("" for none).
// For a change that made it live and was undone.
func (m *Manager) RestoreMarkers(site, id string, pending bool, tag string) error {
	if !m.HasRelease(site, id) {
		return fmt.Errorf("%w: %q", ErrNoRelease, id)
	}
	if id == m.Current(site) {
		return fmt.Errorf("release %s is live", id)
	}
	if tag != "" && !ValidTag(tag) {
		return fmt.Errorf("%q is not a valid tag", tag)
	}
	if pending {
		if err := m.markPending(site, id); err != nil {
			return err
		}
	}
	if tag != "" {
		return m.markTag(site, id, tag)
	}
	return nil
}

// Rollback activates the given release, or the one before the current release
// when id is empty.
func (m *Manager) Rollback(site, id string) (string, error) {
	releases := m.Releases(site)
	if id == "" {
		if m.Current(site) != "" {
			id = m.previous(site, releases)
		}
		if id == "" {
			return "", fmt.Errorf("%w: there is no earlier release to go back to", ErrNoRelease)
		}
	} else {
		found := false
		for _, r := range releases {
			found = found || r == id
		}
		if !found {
			return "", fmt.Errorf("%w: %q", ErrNoRelease, id)
		}
	}
	return id, m.activate(site, id)
}

// Remove deletes all files of a site.
func (m *Manager) Remove(site string) error {
	return os.RemoveAll(m.siteDir(site))
}

func (m *Manager) activate(site, id string) error {
	link := m.Root(site)
	tmp := link + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(filepath.Join("releases", id), tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		return err
	}
	// Once live, a release is no longer pending: going back may return to
	// it. It loses its tag too: it is a normal release now, which closing
	// a pull request does not remove.
	for _, dir := range []string{m.pendingDir(site), m.tagsDir(site)} {
		if err := os.Remove(filepath.Join(dir, id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// prune removes the oldest releases beyond KeepReleases. It never removes
// the live release nor the one Rollback would go back to, however many
// releases were added after them without being made live. Tagged releases
// do not count: of them, the newest of each tag is kept, up to KeepTagged
// tags (the tags with the newest releases). Markers of releases that no
// longer exist are removed too.
func (m *Manager) prune(site string) {
	releases := m.Releases(site)
	cur := m.Current(site)
	keep := map[string]bool{cur: true, m.previous(site, releases): true}
	var normal, tagged []string
	for _, r := range releases {
		if r != cur && m.Tag(site, r) != "" {
			tagged = append(tagged, r)
		} else {
			normal = append(normal, r)
		}
	}
	for i := 0; i < len(normal)-KeepReleases; i++ {
		if !keep[normal[i]] {
			_ = os.RemoveAll(filepath.Join(m.releasesDir(site), normal[i]))
		}
	}
	seen := map[string]bool{}
	for _, r := range slices.Backward(tagged) {
		tag := m.Tag(site, r)
		if seen[tag] || len(seen) >= KeepTagged {
			_ = os.RemoveAll(filepath.Join(m.releasesDir(site), r))
			continue
		}
		seen[tag] = true
	}
	m.removeStaleMarkers(site)
}

// removeStaleMarkers removes pending markers, tags and restore markers of
// releases that no longer exist.
func (m *Manager) removeStaleMarkers(site string) {
	for _, dir := range []string{m.pendingDir(site), m.tagsDir(site), m.restoredDir(site)} {
		markers, _ := os.ReadDir(dir)
		for _, e := range markers {
			if _, err := os.Lstat(filepath.Join(m.releasesDir(site), e.Name())); errors.Is(err, fs.ErrNotExist) {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
}

// stampLen is the length of the timestamp at the start of a release ID.
const stampLen = len("20060102T150405.000Z")

// nextReleaseID returns an ID that sorts after every release of the site.
// "The version before" is defined by that order, so two releases must never
// share a timestamp: the random suffix would then decide which is newer.
func (m *Manager) nextReleaseID(site string) (string, error) {
	m.idMu.Lock()
	defer m.idMu.Unlock()
	last := m.lastStamp[site]
	if rel := m.Releases(site); len(rel) > 0 && len(rel[len(rel)-1]) >= stampLen && rel[len(rel)-1][:stampLen] > last {
		last = rel[len(rel)-1][:stampLen]
	}
	for {
		id, err := newReleaseID()
		if err != nil {
			return "", err
		}
		if id[:stampLen] > last {
			if m.lastStamp == nil {
				m.lastStamp = map[string]string{}
			}
			m.lastStamp[site] = id[:stampLen]
			return id, nil
		}
		time.Sleep(time.Millisecond)
	}
}

func newReleaseID() (string, error) {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return time.Now().UTC().Format("20060102T150405.000Z") + "-" + hex.EncodeToString(b), nil
}

// Archives are untrusted input. Both formats go through the same unpacker:
// only regular files and directories are accepted, every entry name is
// checked, the limits are enforced on the bytes actually read (a header's
// declared size proves nothing), and all writes go through os.Root so no
// entry can escape dir. Ignored entries count toward the limits too: their
// content is read (and decompressed) just the same.
type unpacker struct {
	ctx   context.Context
	root  *os.Root
	total int64
	files int
}

func errTooManyEntries() error {
	return badArchive("archive has more than %d entries", MaxFiles)
}

func errTooLarge() error {
	return badArchive("archive is larger than %d MB when unpacked", MaxUnpackedBytes>>20)
}

// count counts one archive entry, whether it is unpacked or ignored.
func (u *unpacker) count() error {
	if u.files++; u.files > MaxFiles {
		return errTooManyEntries()
	}
	return nil
}

// entryName counts an archive entry, validates its name and returns the
// cleaned form. skip is true for entries that are silently ignored (macOS
// packaging junk, the archive's own root).
func (u *unpacker) entryName(raw string) (name string, skip bool, err error) {
	if err := u.count(); err != nil {
		return "", false, err
	}
	if strings.ContainsRune(raw, '\\') {
		return "", false, badArchive("archive entry %q has a backslash in its name; use forward slashes", raw)
	}
	name = path.Clean(raw)
	if name == "." {
		return "", true, nil
	}
	if !filepath.IsLocal(name) {
		return "", false, badArchive("archive entry %q points outside the site", raw)
	}
	if isJunk(name) {
		return "", true, nil
	}
	return name, false, nil
}

// isJunk reports macOS packaging leftovers that are never part of a site.
func isJunk(name string) bool {
	segments := strings.Split(name, "/")
	for _, s := range segments {
		if s == "__MACOSX" {
			return true
		}
	}
	base := segments[len(segments)-1]
	return base == ".DS_Store" || strings.HasPrefix(base, "._")
}

func (u *unpacker) mkdir(name string) error {
	return u.root.MkdirAll(name, 0o755)
}

func (u *unpacker) writeFile(name string, content io.Reader) error {
	if d := path.Dir(name); d != "." {
		if err := u.root.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	f, err := u.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	err = u.copyLimited(f, name, content)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("unpack %q: %w", name, cerr)
	}
	return err
}

// discard reads the content of an ignored entry, counting it like a written
// one: it has to be decompressed all the same.
func (u *unpacker) discard(name string, content io.Reader) error {
	return u.copyLimited(io.Discard, name, content)
}

// copyLimited copies content to w and counts it toward MaxUnpackedBytes,
// stopping as soon as the limit is exceeded.
func (u *unpacker) copyLimited(w io.Writer, name string, content io.Reader) error {
	r := ctxReader{u.ctx, io.LimitReader(archiveReader{content}, MaxUnpackedBytes-u.total+1)}
	n, err := io.Copy(w, r)
	if err != nil {
		return fmt.Errorf("unpack %q: %w", name, err)
	}
	if u.total += n; u.total > MaxUnpackedBytes {
		return errTooLarge()
	}
	return nil
}

func errLink(name string) error {
	return badArchive("archive entry %q is not a regular file or directory (links are not supported)", name)
}

// extract unpacks the spooled upload into dir. The format is detected from
// the content, never from a file name.
func extract(ctx context.Context, dir string, upload *os.File) error {
	var magic [4]byte
	n, _ := upload.ReadAt(magic[:], 0)
	head := magic[:n]
	if _, err := upload.Seek(0, io.SeekStart); err != nil {
		return err
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	u := &unpacker{ctx: ctx, root: root}

	switch {
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		err = u.untar(upload)
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x05\x06")):
		err = u.unzip(upload)
	default:
		return badArchive("the file is neither a .zip nor a .tar.gz archive")
	}
	if err != nil {
		// A cancelled request is not the archive's fault.
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return err
	}
	return finishRelease(dir)
}

// tarEntryOverhead is what one tar entry may add to the decompressed stream
// besides its content: its header, an extended header with long names, and
// padding to 512-byte blocks. tarTrailer covers the end of the archive.
const (
	tarEntryOverhead = 4 << 10
	tarTrailer       = 32 << 10
)

// streamLimit fails once more than left bytes have been read through it.
type streamLimit struct {
	r    io.Reader
	left int64
	err  error
}

func (l *streamLimit) Read(p []byte) (int, error) {
	if l.left <= 0 {
		return 0, l.err
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}

func (u *unpacker) untar(upload io.Reader) error {
	gz, err := gzip.NewReader(ctxReader{u.ctx, upload})
	if err != nil {
		return badArchive("archive is not a gzipped tar file: %w", err)
	}
	defer gz.Close()
	return u.untarPlain(gz)
}

// maxTarStream bounds a whole tar stream: the contents are counted exactly
// by the unpacker, this covers the rest (headers, extended headers,
// padding), which the tar reader consumes on its own.
func maxTarStream() int64 {
	return MaxUnpackedBytes + int64(MaxFiles)*tarEntryOverhead + tarTrailer
}

// extractTar unpacks an uncompressed tar stream into dir as it is (no
// folder unwrapped).
func extractTar(ctx context.Context, dir string, stream io.ReadSeeker) error {
	if _, err := stream.Seek(0, io.SeekStart); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	u := &unpacker{ctx: ctx, root: root}
	if err := u.untarPlain(ctxReader{ctx, stream}); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return err
	}
	return checkHasFile(dir)
}

func (u *unpacker) untarPlain(stream io.Reader) error {
	limit := &streamLimit{
		r:    stream,
		left: maxTarStream(),
		err:  errTooLarge(),
	}
	tr := tar.NewReader(limit)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if errors.Is(err, limit.err) {
			return limit.err
		}
		if err != nil {
			return badArchive("read archive: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			if err := u.count(); err != nil {
				return err
			}
			continue
		}
		name, skip, err := u.entryName(hdr.Name)
		if err != nil {
			return err
		}
		if skip {
			// Read the ignored content here, where it is counted, instead
			// of letting the next tr.Next skip over it unchecked.
			if err := u.discard(hdr.Name, tr); err != nil {
				return err
			}
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = u.mkdir(name)
		case tar.TypeReg:
			err = u.writeFile(name, tr)
		default:
			err = errLink(hdr.Name)
		}
		if err != nil {
			return err
		}
	}
}

func (u *unpacker) unzip(upload *os.File) error {
	info, err := upload.Stat()
	if err != nil {
		return err
	}
	// zip.NewReader keeps every central directory record in memory, so the
	// number of records is checked first.
	if err := checkZipDirectory(upload, info.Size()); err != nil {
		return err
	}
	zr, err := zip.NewReader(upload, info.Size())
	// Names are checked per entry below, so an "insecure path" notice is moot.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return badArchive("the .zip file is damaged or cannot be read: %w", err)
	}
	for _, zf := range zr.File {
		if err := u.ctx.Err(); err != nil {
			return err
		}
		name, skip, err := u.entryName(zf.Name)
		if err != nil {
			return err
		}
		if skip {
			continue
		}
		mode := zf.Mode()
		switch {
		case mode.IsDir():
			err = u.mkdir(name)
		case mode.Type() != 0:
			err = errLink(zf.Name)
		case zf.Flags&0x1 != 0:
			err = badArchive("archive entry %q is password-protected, which is not supported", zf.Name)
		default:
			err = u.unzipFile(name, zf)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (u *unpacker) unzipFile(name string, zf *zip.File) error {
	rc, err := zf.Open()
	if err != nil {
		return badArchive("unpack %q: %w", zf.Name, err)
	}
	defer rc.Close()
	return u.writeFile(name, rc)
}

// Sizes from the zip format (APPNOTE.TXT).
const (
	zipEndLen         = 22 // end of central directory record, without comment
	zip64LocatorLen   = 20
	zip64EndLen       = 56
	zipDirHeaderLen   = 46 // central directory file header, without names
	zipEndSig         = 0x06054b50
	zip64LocatorSig   = 0x07064b50
	zip64EndSig       = 0x06064b50
	zipDirHeaderSig   = 0x02014b50
	zipEndSearchBytes = 65 * 1024
)

// checkZipDirectory refuses a zip whose central directory has more than
// MaxFiles records, before zip.NewReader allocates one entry per record (and
// preallocates for the count the archive declares). It locates the directory
// the way archive/zip does and walks the records with constant memory. Any
// structural problem is left to zip.NewReader to report.
func checkZipDirectory(r io.ReaderAt, size int64) error {
	tail := min(size, int64(zipEndSearchBytes))
	buf := make([]byte, tail)
	if _, err := r.ReadAt(buf, size-tail); err != nil && err != io.EOF {
		return nil
	}
	p := -1
	for i := len(buf) - zipEndLen; i >= 0; i-- {
		if binary.LittleEndian.Uint32(buf[i:]) == zipEndSig {
			if i+zipEndLen+int(binary.LittleEndian.Uint16(buf[i+20:])) <= len(buf) {
				p = i
			}
			break
		}
	}
	if p < 0 {
		return nil
	}
	end := buf[p:]
	endOffset := size - tail + int64(p)
	records := uint64(binary.LittleEndian.Uint16(end[10:]))
	dirSize := uint64(binary.LittleEndian.Uint32(end[12:]))
	dirOffset := uint64(binary.LittleEndian.Uint32(end[16:]))

	if records == 0xffff || dirSize == 0xffffffff || dirOffset == 0xffffffff {
		var loc [zip64LocatorLen]byte
		if endOffset >= zip64LocatorLen {
			if _, err := r.ReadAt(loc[:], endOffset-zip64LocatorLen); err != nil {
				return nil
			}
		}
		if endOffset >= zip64LocatorLen &&
			binary.LittleEndian.Uint32(loc[0:]) == zip64LocatorSig &&
			binary.LittleEndian.Uint32(loc[4:]) == 0 &&
			binary.LittleEndian.Uint32(loc[16:]) == 1 {
			off := int64(binary.LittleEndian.Uint64(loc[8:]))
			var e [zip64EndLen]byte
			if _, err := r.ReadAt(e[:], off); err != nil || binary.LittleEndian.Uint32(e[0:]) != zip64EndSig {
				return nil
			}
			endOffset = off
			records = binary.LittleEndian.Uint64(e[32:])
			dirSize = binary.LittleEndian.Uint64(e[40:])
			dirOffset = binary.LittleEndian.Uint64(e[48:])
		}
	}
	if records > uint64(MaxFiles) {
		return errTooManyEntries()
	}
	if dirSize > 1<<63-1 || dirOffset > 1<<63-1 {
		return nil
	}
	// The count in the end record is only compared modulo 65536, so the
	// records themselves are counted. archive/zip starts reading either at
	// the declared offset or where the directory must start given its size.
	for _, start := range []int64{int64(dirOffset), endOffset - int64(dirSize)} {
		if start >= 0 && start < size && countZipRecords(r, start, size) > MaxFiles {
			return errTooManyEntries()
		}
	}
	return nil
}

// countZipRecords counts consecutive central directory records from start,
// stopping at the first one that is not complete or once MaxFiles is passed.
func countZipRecords(r io.ReaderAt, start, size int64) int {
	br := bufio.NewReader(io.NewSectionReader(r, start, size-start))
	var h [zipDirHeaderLen]byte
	n := 0
	for n <= MaxFiles {
		if _, err := io.ReadFull(br, h[:]); err != nil || binary.LittleEndian.Uint32(h[0:]) != zipDirHeaderSig {
			break
		}
		names := int(binary.LittleEndian.Uint16(h[28:])) + int(binary.LittleEndian.Uint16(h[30:])) + int(binary.LittleEndian.Uint16(h[32:]))
		if _, err := br.Discard(names); err != nil {
			break
		}
		n++
	}
	return n
}

// finishRelease unwraps a single top-level folder (people often zip the
// folder instead of its contents) and rejects releases without any file.
// All moves happen inside dir, before the release is put in place.
func finishRelease(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) == 1 && entries[0].IsDir() {
		wrapper := filepath.Join(dir, entries[0].Name())
		moved := filepath.Join(dir, ".unwrap")
		if err := os.Rename(wrapper, moved); err != nil {
			return err
		}
		children, err := os.ReadDir(moved)
		if err != nil {
			return err
		}
		for _, c := range children {
			if err := os.Rename(filepath.Join(moved, c.Name()), filepath.Join(dir, c.Name())); err != nil {
				return err
			}
		}
		if err := os.Remove(moved); err != nil {
			return err
		}
	}

	return checkHasFile(dir)
}

// checkHasFile rejects a release without any file.
func checkHasFile(dir string) error {
	hasFile := false
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			hasFile = true
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !hasFile {
		return &archiveError{ErrEmptyArchive}
	}
	return nil
}

// Sites lists the site names that have files below Base.
func (m *Manager) Sites() ([]string, error) {
	entries, err := os.ReadDir(m.Base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	return out, nil
}
