package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/backup/worker"
)

// partSelection is what a backup to a target holds (#179): the parts
// (worker.Part*, nil: every part) and the sites and mailboxes left out.
type partSelection struct {
	parts            []string
	excludeSites     []string
	excludeMailboxes []string
}

// has tells whether the selection holds the part.
func (s partSelection) has(part string) bool { return worker.HasPart(s.parts, part) }

// excludedSites and excludedMailboxes are how many sites and mailboxes the
// backup leaves out: none when it holds no sites or mail at all.
func (s partSelection) excludedSites() int {
	if !s.has(worker.PartSites) {
		return 0
	}
	return len(s.excludeSites)
}

func (s partSelection) excludedMailboxes() int {
	if !s.has(worker.PartMail) {
		return 0
	}
	return len(s.excludeMailboxes)
}

// checkedList collects the values of a flag given several times or with
// commas ("-exclude-site a -exclude-site b,c"), each checked by valid.
type checkedList struct {
	values []string
	valid  func(string) bool
	what   string
}

func (l *checkedList) String() string {
	if l == nil {
		return ""
	}
	return strings.Join(l.values, ",")
}

func (l *checkedList) Set(v string) error {
	for _, s := range strings.Split(v, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if l.valid != nil && !l.valid(s) {
			return fmt.Errorf("%q is not %s", s, l.what)
		}
		if !slices.Contains(l.values, s) {
			l.values = append(l.values, s)
		}
	}
	return nil
}

// selectionOf makes the selection of the flags of "backup-target run".
func selectionOf(parts []string, noMail bool, sites, mailboxes []string) (partSelection, error) {
	p, err := worker.NormalizeParts(parts)
	if err != nil {
		return partSelection{}, err
	}
	if noMail {
		p = slices.DeleteFunc(p, func(s string) bool { return s == worker.PartMail })
	}
	return partSelection{parts: p, excludeSites: sites, excludeMailboxes: mailboxes}, nil
}

// checkExcept checks the names a reading child is told to leave out.
func checkExcept(list []string, valid func(string) bool, what string) error {
	if len(list) > worker.MaxExcluded {
		return fmt.Errorf("too many %ss to leave out", what)
	}
	for _, s := range list {
		if !valid(s) {
			return fmt.Errorf("%q is not a valid %s", s, what)
		}
	}
	return nil
}
