package dav

import (
	"encoding/xml"
	"net/http"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/sched"
)

// Finding attendees (G5a): principal-property-search (RFC 3744 section
// 9.4) over displayname and calendar-user-address-set (and the email
// address set Apple's lookup also asks for) of the mailboxes of the
// signed-in mailbox's organisation that are not hidden from the
// directory. The principals found are answered with these properties
// only; their homes and anything else stay invisible.

// maxPrincipalResults bounds one search.
const maxPrincipalResults = 50

// calUserType is the calendar-user-type (RFC 6638 section 2.4.2) of a
// mailbox: ROOM or RESOURCE for rooms and equipment (G5b-2), INDIVIDUAL
// for personal and shared mailboxes.
func calUserType(m *config.Mailbox) string {
	if !m.Resource() {
		return "INDIVIDUAL"
	}
	if m.Policy().Type == config.ResourceEquipment {
		return "RESOURCE"
	}
	return "ROOM"
}

func (h *Handler) principalSearchSet(w http.ResponseWriter) {
	item := func(name xml.Name, desc string) string {
		return elem(dn("principal-search-property"), elem(dn("prop"), elem(name, ""))+elem(dn("description"), escText(desc)))
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>` + "\n" +
		`<d:principal-search-property-set xmlns:d="DAV:" xmlns:c="` + nsCal + `">` +
		item(pDisplayName, "Name") + item(pCalUserAddrSet, "E-mail address") + item(pCalUserType, "Kind") +
		"</d:principal-search-property-set>\n"))
}

// searchTerm is one property-search: the properties it looks at and the
// text.
type searchTerm struct {
	names []xml.Name
	text  string
	mode  string // "starts-with", "equals" or "contains"
}

// matchesExactly compares a fixed value, such as a calendar-user-type,
// whatever the match type: "ROOM" never finds "INDIVIDUAL" by a part.
func (t searchTerm) matchesExactly(v string) bool {
	return strings.EqualFold(strings.TrimSpace(t.text), v)
}

func (t searchTerm) matches(values []string) bool {
	q := strings.ToLower(strings.TrimSpace(t.text))
	if q == "" {
		return false
	}
	for _, v := range values {
		v = strings.ToLower(v)
		switch t.mode {
		case "equals":
			if v == q {
				return true
			}
		case "starts-with":
			if strings.HasPrefix(v, q) {
				return true
			}
			for _, word := range strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == '.' || r == '-' || r == '@' || r == '_' }) {
				if strings.HasPrefix(word, q) {
					return true
				}
			}
		default:
			if strings.Contains(v, q) {
				return true
			}
		}
	}
	return false
}

func (h *Handler) principalSearch(w http.ResponseWriter, pc *propCtx, root *node) {
	rq := pc.rq
	anyOf := false
	if v, ok := root.attrValue("test"); ok && v == "anyof" {
		anyOf = true
	}
	var terms []searchTerm
	for _, ps := range root.children(dn("property-search")) {
		t := searchTerm{}
		for _, p := range ps.child(dn("prop")).kidsOrNil() {
			t.names = append(t.names, p.name)
		}
		m := ps.child(dn("match"))
		t.text = m.textOrEmpty()
		if m != nil {
			t.mode, _ = m.attrValue("match-type")
		}
		terms = append(terms, t)
	}
	if len(terms) > 10 {
		terms = terms[:10]
	}
	pr := parsePropRequest(root)
	if pr.allprop || pr.propname {
		pr = propRequest{names: []xml.Name{pDisplayName, pCalUserAddrSet}}
	}
	org, _ := rq.dir.OrganisationOf(rq.user.StorageID)
	ms := newMS(w)
	found := 0
	cfg := rq.dir.Config()
	for i := range cfg.Mailboxes {
		m := &cfg.Mailboxes[i]
		if found >= maxPrincipalResults || len(terms) == 0 {
			break
		}
		if o, ok := rq.dir.OrganisationOf(m.StorageID); !ok || o != org || hidden(m) {
			continue
		}
		addrs := sched.DirectoryAddresses(rq.dir, m)
		ok := !anyOf
		for _, t := range terms {
			hit := false
			for _, n := range t.names {
				switch n {
				case pDisplayName:
					hit = hit || t.matches([]string{m.DisplayName})
				case pCalUserAddrSet, pEmailAddressSet:
					hit = hit || t.matches(addrs)
				case pCalUserType:
					hit = hit || t.matchesExactly(calUserType(m))
				}
			}
			if anyOf && hit {
				ok = true
			}
			if !anyOf && !hit {
				ok = false
			}
		}
		if !ok {
			continue
		}
		found++
		ms.response(w, principalPath(m), principalProps(m, addrs, pr.names))
	}
	ms.end(w, "")
}

// principalProps are the properties of another mailbox's principal a
// search shows.
func principalProps(m *config.Mailbox, addrs []string, names []xml.Name) []propResult {
	var out []propResult
	for _, n := range names {
		r := propResult{name: n, status: http.StatusOK}
		switch n {
		case pDisplayName:
			v := m.DisplayName
			if v == "" {
				v = m.Address
			}
			r.inner = escText(v)
		case pCalUserAddrSet:
			for _, a := range addrs {
				r.inner += href("mailto:" + a)
			}
		case pEmailAddressSet:
			for _, a := range addrs {
				r.inner += elem(xml.Name{Space: nsCS, Local: "email-address"}, escText(a))
			}
		case pCalUserType:
			r.inner = calUserType(m)
		case pPrincipalURL:
			r.inner = href(principalPath(m))
		case pResourceType:
			r.inner = elem(dn("principal"), "")
		default:
			r.status = http.StatusNotFound
		}
		out = append(out, r)
	}
	return out
}
