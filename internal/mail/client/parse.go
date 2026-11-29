package client

import (
	"bytes"
	"io"
	"mime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	gomessage "github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
	"golang.org/x/net/html"

	"github.com/danielgtmn/ownpanel/internal/mail/msgtext"
)

// Parsing stored messages. Everything here is untrusted input: sizes are
// bounded, nesting is bounded, broken parts are skipped.

const (
	// maxDepth bounds the nesting of MIME parts looked at.
	maxDepth = 20
	// maxParts bounds the parts of one message looked at.
	maxParts = 500
	// maxHTMLBytes is the most HTML read to turn into text.
	maxHTMLBytes = 4 << 20
	// snippetRunes is the length of a summary's snippet.
	snippetRunes = 200
	// maxScanBytes is the most of one message a full read looks at (as
	// IMAP SEARCH TEXT).
	maxScanBytes = 64 << 20
)

// Address is a mailbox in a header field.
type Address struct {
	Name  string
	Email string
}

// Attachment is a part of a message that is not its text.
type Attachment struct {
	// Index numbers attachments from 1 in the order they appear.
	Index       int
	Filename    string
	ContentType string
	// Size is the decoded size in bytes (as far as it was read).
	Size int64
	// Inline: shown within the message (pictures in HTML mail).
	Inline bool
}

// parsed is what one read of a message found.
type parsed struct {
	header    mail.Header
	headerOK  bool
	text      string // the plain text, or the HTML turned into text
	textCut   bool
	fromHTML  bool
	atts      []Attachment
	matched   bool   // the text pattern was found (when one was given)
	capture   []byte // the attachment asked for
	captureCT string
	captureFN string
	captureOK bool
	tooLarge  bool // the attachment asked for is larger than allowed
}

// parseOptions say what a read looks for.
type parseOptions struct {
	// textLimit is the most bytes of text kept.
	textLimit int
	// pattern (lowercase) is looked for in text parts and header fields.
	pattern string
	// want is the attachment (Index) to capture, 0 for none.
	want int
	// skipBody reads the header only.
	skipBody bool
}

// parse reads a message from r (already bounded by the caller).
func parse(r io.Reader, o parseOptions) *parsed {
	p := &parsed{}
	h, body, err := msgtext.ReadHeader(r)
	if err != nil {
		return p
	}
	p.header, p.headerOK = mail.Header{Header: gomessage.Header{Header: h}}, true
	if o.pattern != "" && msgtext.MatchHeaderFields(p.header.Fields(), o.pattern) {
		p.matched = true
	}
	if o.skipBody {
		return p
	}
	e, _ := gomessage.New(gomessage.Header{Header: h}, body)
	if e == nil {
		return p
	}
	w := &walker{p: p, o: o}
	w.walk(e, 0)
	switch {
	case w.plainSet:
		p.text, p.textCut = strings.ReplaceAll(w.plain, "\r\n", "\n"), w.plainCut
	case w.htmlSet:
		p.text, p.fromHTML = htmlToText(w.html), true
		p.textCut = w.htmlCut
		if len(p.text) > o.textLimit {
			p.text, p.textCut = cutUTF8(p.text, o.textLimit), true
		}
	}
	return p
}

type walker struct {
	p        *parsed
	o        parseOptions
	parts    int
	plain    string
	plainSet bool
	plainCut bool
	html     string
	htmlSet  bool
	htmlCut  bool
}

func (w *walker) walk(e *gomessage.Entity, depth int) {
	w.parts++
	if depth > maxDepth || w.parts > maxParts {
		return
	}
	if depth > 0 && w.o.pattern != "" && !w.p.matched && msgtext.MatchHeaderFields(e.Header.Fields(), w.o.pattern) {
		w.p.matched = true
	}
	if mr := e.MultipartReader(); mr != nil {
		for {
			part, err := mr.NextPart()
			if err != nil {
				return
			}
			w.walk(part, depth+1)
		}
	}
	ct, params, _ := e.Header.ContentType()
	if ct == "" {
		ct = "text/plain"
	}
	disp, dparams, _ := e.Header.ContentDisposition()
	filename := dparams["filename"]
	if filename == "" {
		filename = params["name"]
	}
	filename = cleanName(filename)
	isText := strings.HasPrefix(ct, "text/")
	attachment := disp == "attachment" || filename != "" || (!isText && ct != "")
	if !attachment && ct == "text/plain" && !w.plainSet {
		buf, cut := w.read(e.Body, w.o.textLimit)
		w.plain, w.plainSet, w.plainCut = toUTF8(buf), true, cut
		return
	}
	if !attachment && ct == "text/html" && !w.htmlSet {
		buf, cut := w.read(e.Body, maxHTMLBytes)
		w.html, w.htmlSet, w.htmlCut = toUTF8(buf), true, cut
		return
	}
	if !attachment {
		// Another text part (an alternative already read): only searched.
		w.read(e.Body, 0)
		return
	}
	idx := len(w.p.atts) + 1
	a := Attachment{Index: idx, Filename: filename, ContentType: ct, Inline: disp == "inline" || (disp == "" && e.Header.Get("Content-Id") != "")}
	if idx == w.o.want {
		buf, cut := w.readAll(e.Body, MaxAttachmentBytes)
		w.p.capture, w.p.captureCT, w.p.captureFN, w.p.captureOK, w.p.tooLarge = buf, ct, filename, true, cut
		a.Size = int64(len(buf))
		if cut {
			n, _ := io.Copy(io.Discard, e.Body)
			a.Size += n
		}
	} else if w.o.pattern != "" && (isText || strings.HasPrefix(ct, "message/")) {
		buf, _ := w.read(e.Body, 0)
		a.Size = int64(len(buf))
	} else {
		a.Size, _ = io.Copy(io.Discard, e.Body)
	}
	w.p.atts = append(w.p.atts, a)
}

// read reads a text part, looks for the pattern in all of it (bounded by
// the caller's reader) and keeps up to keep bytes.
func (w *walker) read(r io.Reader, keep int) (string, bool) {
	if w.o.pattern == "" || w.p.matched {
		buf, cut := w.readAll(r, keep)
		return string(buf), cut
	}
	all, _ := io.ReadAll(r)
	if bytes.Contains(bytes.ToLower(all), []byte(w.o.pattern)) {
		w.p.matched = true
	}
	if len(all) > keep {
		return string(all[:keep]), true
	}
	return string(all), false
}

// readAll reads up to limit bytes; cut tells whether there was more.
func (w *walker) readAll(r io.Reader, limit int) ([]byte, bool) {
	if limit <= 0 {
		io.Copy(io.Discard, r)
		return nil, false
	}
	buf, _ := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if len(buf) > limit {
		return buf[:limit], true
	}
	return buf, false
}

// toUTF8 makes s valid UTF-8 (go-message decodes known charsets; anything
// left is replaced).
func toUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "�")
}

// cutUTF8 cuts s to at most n bytes without splitting a character.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// cleanName decodes a file name and strips paths and control characters.
func cleanName(s string) string {
	if d, err := new(mime.WordDecoder).DecodeHeader(s); err == nil {
		s = d
	}
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		s = s[i+1:]
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, toUTF8(s))
	return cutUTF8(s, 255)
}

// snippet is the start of a text, on one line.
func snippet(text string) string {
	f := strings.Fields(text)
	var b strings.Builder
	for _, w := range f {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(w)
		if utf8.RuneCountInString(b.String()) >= snippetRunes {
			break
		}
	}
	s := b.String()
	if utf8.RuneCountInString(s) > snippetRunes {
		s = string([]rune(s)[:snippetRunes]) + "…"
	}
	return s
}

// addresses reads an address header field; unparsable values are kept as
// a name.
func addresses(h mail.Header, key string) []Address {
	out := []Address{}
	list, err := h.AddressList(key)
	if err != nil {
		if v, _ := h.Text(key); strings.TrimSpace(v) != "" {
			out = append(out, Address{Name: cutUTF8(toUTF8(strings.TrimSpace(v)), 998)})
		}
		return out
	}
	for _, a := range list {
		out = append(out, Address{Name: toUTF8(a.Name), Email: toUTF8(a.Address)})
	}
	return out
}

// headerText is a header field decoded, on one line.
func headerText(h mail.Header, key string) string {
	v, err := h.Text(key)
	if err != nil {
		v = h.Get(key)
	}
	return cutUTF8(strings.Join(strings.Fields(toUTF8(v)), " "), 998)
}

// messageIDs reads the ids of a Message-ID, In-Reply-To or References
// field.
func messageIDs(h mail.Header, key string) []string {
	ids, err := h.MsgIDList(key)
	if err != nil {
		return nil
	}
	if len(ids) > 100 {
		ids = ids[len(ids)-100:]
	}
	return ids
}

func headerDate(h mail.Header, fallback time.Time) time.Time {
	t, err := h.Date()
	if err != nil || t.IsZero() {
		return fallback
	}
	return t
}

// htmlToText turns HTML into readable text: blocks on lines of their own,
// links with their address, scripts and styles left out.
func htmlToText(src string) string {
	z := html.NewTokenizer(strings.NewReader(src))
	var b strings.Builder
	skip := 0
	var href string
	newline := func() {
		s := b.String()
		if s != "" && !strings.HasSuffix(s, "\n") {
			b.WriteByte('\n')
		}
	}
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return tidy(b.String())
		case html.TextToken:
			if skip == 0 {
				t := strings.Join(strings.Fields(string(z.Text())), " ")
				if t != "" {
					s := b.String()
					if s != "" && !strings.HasSuffix(s, "\n") && !strings.HasSuffix(s, " ") {
						b.WriteByte(' ')
					}
					b.WriteString(t)
				}
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			tag := string(name)
			switch tag {
			case "script", "style", "head", "title", "noscript", "template":
				if tt == html.StartTagToken {
					skip++
				} else if tt == html.EndTagToken && skip > 0 {
					skip--
				}
				continue
			}
			if skip > 0 {
				continue
			}
			switch tag {
			case "br":
				b.WriteByte('\n')
			case "p", "div", "tr", "table", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "ul", "ol", "hr", "pre", "section", "article", "header", "footer":
				newline()
			case "li":
				if tt == html.StartTagToken {
					newline()
					b.WriteString("- ")
				}
			case "a":
				if tt == html.StartTagToken {
					href = ""
					for hasAttr {
						var k, v []byte
						k, v, hasAttr = z.TagAttr()
						if string(k) == "href" {
							href = string(v)
						}
					}
				} else if tt == html.EndTagToken {
					if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") || strings.HasPrefix(href, "mailto:") {
						b.WriteString(" (" + cutUTF8(href, 500) + ")")
					}
					href = ""
				}
			}
		}
	}
}

// tidy trims lines and keeps at most one empty line in a row.
func tidy(s string) string {
	var out []string
	blank := 0
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
