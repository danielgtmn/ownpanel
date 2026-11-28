package repo

import (
	"strings"
	"time"
)

// vectorParts is what the pinned target in testdata/v1 holds: a file part,
// a part over several pages with an empty file, a file exactly one chunk
// long, files of several chunks, a chunk shared by two files, a name that
// is not UTF-8, a folder and a link, mail, and an empty part.
func vectorParts() []Part {
	page := strings.Repeat("<p>compressible</p>\n", 30)
	return []Part{
		{Name: "ownpanel.db", File: fileOf("SQLite format 3\x00 not really a database")},
		{Name: "sites", Tar: tarOf(
			file{name: "sites", dir: true, mode: 0o755},
			file{name: "sites/blog/current", link: "releases/r2"},
			file{name: "sites/blog/releases/r1", dir: true, mode: 0o755},
			file{name: "sites/blog/releases/r1/B\x81cher.pdf", body: "%PDF"},
			file{name: "sites/blog/releases/r1/empty", body: ""},
			file{name: "sites/blog/releases/r1/exact.bin", body: big("exact", vectorChunk)},
			file{name: "sites/blog/releases/r1/index.html", body: page},
			file{name: "sites/blog/releases/r1/noise.bin", body: big("noise", 300)},
			file{name: "sites/blog/releases/r2/index.html", body: page},
		)},
		{Name: "mail", Tar: tarOf(
			file{name: "mail/messages/" + storageID + "/1.eml", body: "Subject: pinned\r\n\r\nformat v1\r\n", mode: 0o600},
		)},
		{Name: "mail-tls", Tar: tarOf()},
	}
}

const vectorChunk = 256

// vectorTime is when the vector's snapshot was taken.
var vectorTime = time.Date(2026, 11, 28, 3, 0, 0, 123456789, time.UTC)

// vectorTune sets what the vector was written with: chunks of 256 bytes,
// short pages, the vector's time.
func vectorTune(r *Repo) *Repo {
	r.chunkSize = vectorChunk
	r.pageBits, r.pageMin, r.pageMax = 1, 2, 600
	r.now = func() time.Time { return vectorTime }
	return r
}
