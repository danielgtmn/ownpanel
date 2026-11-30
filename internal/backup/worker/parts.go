package worker

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Parts of a backup as people choose them per target (#179). They are
// names in the API, the job and status.json; each stands for one or more
// parts of a snapshot (RepoParts).
const (
	// PartPanel is the panel's database and secret.key; always backed up.
	PartPanel = "panel"
	// PartSites is the files of the sites and the data of the apps.
	PartSites = "sites"
	// PartCertificates is Caddy's certificate storage.
	PartCertificates = "certificates"
)

// retiredPartMail is the part of the mail service's data in versions with
// e-mail, which moved to OwnMail. Stored choices and results of those
// versions may still name it; DropRetiredParts and ParseStatus drop it.
const retiredPartMail = "mail"

// AllParts are the parts in their order.
var AllParts = []string{PartPanel, PartSites, PartCertificates}

// DropRetiredParts returns parts without the parts that no longer exist
// (the mail part of versions with e-mail), for choices stored by those
// versions. nil stays nil (every part).
func DropRetiredParts(parts []string) []string {
	if parts == nil || !slices.Contains(parts, retiredPartMail) {
		return parts
	}
	return slices.DeleteFunc(slices.Clone(parts), func(p string) bool { return p == retiredPartMail })
}

// Names of the parts of a snapshot (those of internal/backup; repeated
// here so this package does not depend on it, and checked by a test of
// cmd/ownpaneld).
const (
	RepoDB    = "ownpanel.db"
	RepoKey   = "secret.key"
	RepoSites = "sites"
	RepoCaddy = "caddy"
	// RepoAppData is the data of the apps (#147), backed up with the
	// sites.
	RepoAppData = "app-data"
	// RepoDatabases are the dumps of the databases (#241), backed up with
	// the sites.
	RepoDatabases = "databases"
)

// RepoParts are the parts of a snapshot each part stands for.
var RepoParts = map[string][]string{
	PartPanel:        {RepoDB, RepoKey},
	PartSites:        {RepoSites, RepoAppData, RepoDatabases},
	PartCertificates: {RepoCaddy},
}

// ResultParts are the names of the sizes of a finished run (PartResult),
// in their order: the parts, with the data of the apps and the databases
// apart from the sites they are backed up with, so people see what takes
// the room.
var ResultParts = []string{PartPanel, PartSites, RepoAppData, RepoDatabases, PartCertificates}

// ResultPartOf returns the name a part of a snapshot is counted under in
// a run's sizes ("" if none).
func ResultPartOf(repoPart string) string {
	if repoPart == RepoAppData || repoPart == RepoDatabases {
		return repoPart
	}
	return PartOf(repoPart)
}

// PartOf returns the part a part of a snapshot belongs to ("" if none).
func PartOf(repoPart string) string {
	for _, p := range AllParts {
		if slices.Contains(RepoParts[p], repoPart) {
			return p
		}
	}
	return ""
}

// Limits of exclusions in a job.
const (
	MaxExcluded = 10000
)

var (
	// siteNameRe is a site name (store.ValidateName).
	siteNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// ValidSiteName tells whether name has the form of a site name.
func ValidSiteName(name string) bool { return siteNameRe.MatchString(name) }

// NormalizeParts checks a choice of parts and returns it in order with
// PartPanel added. nil (no choice made) means every part; an empty choice
// means PartPanel only. Unknown names are refused in words for people.
func NormalizeParts(in []string) ([]string, error) {
	if in == nil {
		return slices.Clone(AllParts), nil
	}
	out := []string{}
	for _, p := range AllParts {
		if p == PartPanel || slices.Contains(in, p) {
			out = append(out, p)
		}
	}
	for _, p := range in {
		if !slices.Contains(AllParts, p) {
			return nil, fmt.Errorf("%q is not a part of a backup; choose from %s", truncateText(p, 40), strings.Join(AllParts, ", "))
		}
	}
	return out, nil
}

// canonicalParts: parts as NormalizeParts returns them (nil, every part,
// is allowed too).
func canonicalParts(p []string) bool {
	if p == nil {
		return true
	}
	n, err := NormalizeParts(p)
	return err == nil && slices.Equal(n, p)
}

// HasPart tells whether parts (nil: all) holds part.
func HasPart(parts []string, part string) bool {
	return parts == nil || slices.Contains(parts, part)
}

func truncateText(s string, n int) string {
	if len(s) > n {
		s = s[:n] + "…"
	}
	return strings.ToValidUTF8(s, "")
}

// validExclusions checks the excluded site names: well formed, no
// repeats, not too many.
func validExclusions(list []string, valid func(string) bool) bool {
	if len(list) > MaxExcluded {
		return false
	}
	seen := make(map[string]bool, len(list))
	for _, s := range list {
		if !valid(s) || seen[s] {
			return false
		}
		seen[s] = true
	}
	return true
}

// Progress is how far the run under way is, in status.json.
type Progress struct {
	// Part is the part being backed up; Done the parts before it.
	Part string   `json:"part"`
	Done []string `json:"done"`
	// Files, Bytes, NewBytes and Uploaded so far, over all parts.
	Files     int64     `json:"files"`
	Bytes     int64     `json:"bytes"`
	NewBytes  int64     `json:"new_bytes"`
	Uploaded  int64     `json:"uploaded"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Valid tells whether the progress is well-formed.
func (p Progress) Valid() bool {
	if !slices.Contains(AllParts, p.Part) || len(p.Done) >= len(AllParts) || p.UpdatedAt.IsZero() {
		return false
	}
	for i, d := range p.Done {
		if !slices.Contains(AllParts, d) || d == p.Part || slices.Contains(p.Done[:i], d) {
			return false
		}
	}
	return p.Files >= 0 && p.Bytes >= 0 && p.NewBytes >= 0 && p.Uploaded >= 0
}

// PartResult is the size of one part of a finished run.
type PartResult struct {
	Name     string `json:"name"`
	Files    int64  `json:"files"`
	Bytes    int64  `json:"bytes"`
	NewBytes int64  `json:"new_bytes"`
}

// validPartResults: known parts (ResultParts) in order, each once, no
// negative sizes.
func validPartResults(list []PartResult) bool {
	if len(list) > len(ResultParts) {
		return false
	}
	last := -1
	for _, p := range list {
		i := slices.Index(ResultParts, p.Name)
		if i <= last || p.Files < 0 || p.Bytes < 0 || p.NewBytes < 0 {
			return false
		}
		last = i
	}
	return true
}

// errExclusions is returned by Job.Validate for bad exclusions.
var errExclusions = errors.New("backup job: the sites left out are not valid")
