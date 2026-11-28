package repo

import "strings"

// vectorParts is what the pinned target in testdata/v1 holds.
func vectorParts() []Part {
	return []Part{
		{Name: "ownpanel.db", File: fileOf("SQLite format 3\x00 not really a database")},
		{Name: "sites", Tar: tarOf(
			file{name: "sites", dir: true, mode: 0o755},
			file{name: "sites/blog/releases/r1/index.html", body: strings.Repeat("<p>compressible</p>\n", 30)},
			file{name: "sites/blog/releases/r1/noise.bin", body: big("noise", 300)},
			file{name: "sites/blog/current", link: "releases/r1"},
		)},
		{Name: "mail", Tar: tarOf(
			file{name: "mail/messages/" + storageID + "/1.eml", body: "Subject: pinned\r\n\r\nformat v1\r\n", mode: 0o600},
		)},
	}
}
