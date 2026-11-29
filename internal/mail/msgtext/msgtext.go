// Package msgtext reads stored messages for searching: the header with a
// size cap, and text matching in header fields and text parts. IMAP SEARCH
// (package imapd) and the mail operations of package client use it, so both
// find the same messages for the same words.
//
// Messages are untrusted input: headers are read at most MaxHeaderBytes,
// and callers bound the body they hand in.
package msgtext

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"

	gomessage "github.com/emersion/go-message"
	_ "github.com/emersion/go-message/charset" // decode the usual charsets
	"github.com/emersion/go-message/textproto"
)

// MaxHeaderBytes bounds how much of a message's header is read. A message
// whose header is longer matches no header criterion.
const MaxHeaderBytes = 1 << 20

// ErrHeaderTooLong: the header did not end within MaxHeaderBytes.
var ErrHeaderTooLong = errors.New("header too long")

// headerCap passes reads through, but while capped fails once more than n
// bytes were read: the header of a message must end within them.
type headerCap struct {
	r      io.Reader
	n      int64
	capped bool
}

func (h *headerCap) Read(p []byte) (int, error) {
	if !h.capped {
		return h.r.Read(p)
	}
	if h.n <= 0 {
		return 0, ErrHeaderTooLong
	}
	if int64(len(p)) > h.n {
		p = p[:h.n]
	}
	n, err := h.r.Read(p)
	h.n -= int64(n)
	return n, err
}

// ReadHeader reads the header of a message from r, at most MaxHeaderBytes
// of it, and returns it with a reader of the body.
func ReadHeader(r io.Reader) (textproto.Header, io.Reader, error) {
	hc := &headerCap{r: r, n: MaxHeaderBytes, capped: true}
	br := bufio.NewReader(hc)
	h, err := textproto.ReadHeader(br)
	hc.capped = false
	return h, br, err
}

// MatchHeaderFields tells whether one of fields contains pattern, without
// case; "" matches when there is at least one field.
func MatchHeaderFields(fields gomessage.HeaderFields, pattern string) bool {
	if pattern == "" {
		return fields.Len() > 0
	}
	pattern = strings.ToLower(pattern)
	for fields.Next() {
		v, _ := fields.Text()
		if strings.Contains(strings.ToLower(v), pattern) {
			return true
		}
	}
	return false
}

// MatchEntity tells whether pattern (lowercase) is in a text part of e,
// or with includeHeader in one of its header fields.
func MatchEntity(e *gomessage.Entity, pattern string, includeHeader bool) bool {
	if includeHeader && MatchHeaderFields(e.Header.Fields(), pattern) {
		return true
	}
	if mr := e.MultipartReader(); mr != nil {
		for {
			part, err := mr.NextPart()
			if err != nil {
				return false
			}
			if MatchEntity(part, pattern, includeHeader) {
				return true
			}
		}
	}
	t, _, _ := e.Header.ContentType()
	if t != "" && !strings.HasPrefix(t, "text/") && !strings.HasPrefix(t, "message/") {
		return false
	}
	buf, err := io.ReadAll(e.Body)
	if err != nil && len(buf) == 0 {
		return false
	}
	return bytes.Contains(bytes.ToLower(buf), []byte(pattern))
}
