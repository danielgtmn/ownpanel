package sched

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-ical"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// ApplyReply applies an attendee's REPLY to the organiser's copy of the
// event (stored, changed in place) and tells whether anything changed.
// from is the address the reply came from: every component of the reply
// must name exactly that attendee, who must be listed in the stored
// component it answers (the whole event, or the occurrence of its
// RECURRENCE-ID when the stored event has an override for it). A reply
// whose SEQUENCE is lower than the stored one's, or whose DTSTAMP is older
// than the last reply applied for the attendee, changes nothing. Only the
// attendee's PARTSTAT and SCHEDULE-STATUS change.
//
// A reply without a DTSTAMP that can be read, or one more than a day in
// the future (now), changes nothing either.
//
// An answer to one occurrence the stored event has no override for makes
// the server create one (G5b-1b): a slim copy of the master for that
// occurrence (what identifies it, its time, summary, place, status and
// the attendees; no description, attachments or alarms), marked as the
// server's (propReplyOverride), with only the attendee's answer changed;
// only when the occurrence exists, the answer differs from the attendee's
// answer to the whole series, the event has fewer than MaxReplyOverrides
// such overrides, and the event with it stays within MaxCopyBytes.
func ApplyReply(stored, reply *ical.Calendar, from string, now time.Time) bool {
	applied, _ := applyReply(stored, reply, from, now)
	return len(applied) > 0
}

// applyReply is ApplyReply; applied are the components of stored the
// reply changed; refused tells that an answer to an occurrence was not
// applied because the event has MaxReplyOverrides overrides the server
// made already or would grow past MaxCopyBytes.
func applyReply(stored, reply *ical.Calendar, from string, now time.Time) (applied []*ical.Component, refused bool) {
	if !strings.EqualFold(propText(reply.Component, ical.PropMethod), MethodReply) || UID(reply) == "" || UID(reply) != UID(stored) {
		return nil, false
	}
	size := -1
	byKey := map[string]*ical.Component{}
	made := 0
	for _, c := range events(stored) {
		byKey[davobj.RecurrenceKey(stored, c)] = c
		if marked(c) {
			made++
		}
	}
	for _, rc := range events(reply) {
		if propText(rc, ical.PropUID) != UID(stored) {
			continue
		}
		ats := rc.Props.Values(ical.PropAttendee)
		if len(ats) != 1 || Address(ats[0].Value) != from {
			continue
		}
		key := davobj.RecurrenceKey(reply, rc)
		target := byKey[key]
		base := target
		if base == nil {
			// An occurrence without an override: answered against the
			// series.
			if key == "" {
				continue
			}
			if base = master(stored); base == nil || base.Props.Get(ical.PropRecurrenceID) != nil {
				continue
			}
		}
		if org, _ := Organizer(stored); org == "" {
			continue
		}
		at := attendeeIn(base, from)
		if at == nil || seqOf(rc) < seqOf(base) {
			continue
		}
		ps := partStat(&ats[0])
		if !tokenRe.MatchString(ps) {
			continue
		}
		p := rc.Props.Get(ical.PropDateTimeStamp)
		if p == nil {
			continue
		}
		t, err := time.Parse(stampFormat, strings.TrimSpace(p.Value))
		if err != nil || t.After(now.Add(24*time.Hour)) {
			continue
		}
		stamp := t.UTC().Format(stampFormat)
		if last := at.Params.Get(paramReplyStamp); last != "" && stamp < last {
			continue
		}
		if target == nil {
			if partStat(at) == ps {
				// The same answer as for the series: nothing to keep apart.
				continue
			}
			if made >= MaxReplyOverrides {
				refused = true
				continue
			}
			start, dur, ok := davobj.Occurrence(stored, base, key)
			if !ok {
				continue
			}
			ov := replyOverride(base, start, dur)
			if size < 0 {
				size = len(Encode(stored))
			}
			grow := len(davobj.EncodeCalendar(&ical.Calendar{Component: ov}))
			if size+grow > MaxCopyBytes {
				// The event could no longer be passed on to the attendees.
				refused = true
				continue
			}
			size += grow
			target = ov
			stored.Children = append(stored.Children, target)
			byKey[key] = target
			made++
			at = attendeeIn(target, from)
		}
		if partStat(at) != ps || at.Params.Get(ParamScheduleStatus) != StatusSuccess || at.Params.Get(paramReplyStamp) != stamp {
			at.Params.Set(ParamPartStat, ps)
			at.Params.Set(ParamScheduleStatus, StatusSuccess)
			at.Params.Set(paramReplyStamp, stamp)
			applied = append(applied, target)
		}
	}
	return applied, refused
}

// overrideProps are what a server-made override takes from the master:
// what identifies the event, what shows for the occurrence and who takes
// part.
var overrideProps = []string{ical.PropUID, ical.PropDateTimeStamp, ical.PropSequence, ical.PropSummary, ical.PropLocation, ical.PropStatus,
	ical.PropClass, ical.PropTransparency, ical.PropOrganizer, ical.PropAttendee}

// replyOverride is the override the server makes of master m for the
// occurrence starting at start (written as m's DTSTART) lasting dur.
func replyOverride(m *ical.Component, start ical.Prop, dur time.Duration) *ical.Component {
	n := ical.NewComponent(m.Name)
	for _, name := range overrideProps {
		if list := m.Props[name]; len(list) > 0 {
			n.Props[name] = cloneProps(list)
		}
	}
	n.Props.Set(&start)
	rid := ical.Prop{Name: ical.PropRecurrenceID, Params: ical.Params{}, Value: start.Value}
	for k, v := range start.Params {
		rid.Params[k] = append([]string(nil), v...)
	}
	n.Props.Set(&rid)
	if dur > 0 {
		n.Props.Set(&ical.Prop{Name: ical.PropDuration, Params: ical.Params{}, Value: davobj.FormatDuration(dur)})
	}
	n.Props.Set(&ical.Prop{Name: propReplyOverride, Params: ical.Params{}, Value: "1"})
	return n
}

// Incoming replies.

const (
	// maxReplyMessage: larger messages are not looked at for a reply.
	maxReplyMessage = 4 << 20
	maxParts        = 50
	maxDepth        = 4
)

// FindReply looks for an iTIP REPLY in a message: a text/calendar part
// (the message itself or one of its MIME parts) whose METHOD is REPLY. It
// returns the calendar and the message's one From address, or nil.
func FindReply(r io.Reader, size int64) (*ical.Calendar, string) {
	if size > maxReplyMessage {
		return nil, ""
	}
	msg, err := mail.ReadMessage(bufio.NewReader(io.LimitReader(r, maxReplyMessage)))
	if err != nil {
		return nil, ""
	}
	froms, err := msg.Header.AddressList("From")
	if err != nil || len(froms) != 1 {
		return nil, ""
	}
	from := directory.Normalize(froms[0].Address)
	parts := 0
	data := findCalendar(textproto.MIMEHeader(msg.Header), msg.Body, 0, &parts)
	if data == nil {
		return nil, ""
	}
	cal, err := davobj.DecodeCalendar(data)
	if err != nil || !strings.EqualFold(propText(cal.Component, ical.PropMethod), MethodReply) {
		return nil, ""
	}
	return cal, from
}

func findCalendar(h textproto.MIMEHeader, body io.Reader, depth int, parts *int) []byte {
	ct := h.Get("Content-Type")
	if ct == "" {
		ct = "text/plain"
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return nil
	}
	switch {
	case mt == davobj.CalendarType:
		if m := params["method"]; m != "" && !strings.EqualFold(m, MethodReply) {
			return nil
		}
		var r io.Reader = body
		switch strings.ToLower(strings.TrimSpace(h.Get("Content-Transfer-Encoding"))) {
		case "base64":
			r = base64.NewDecoder(base64.StdEncoding, &stripSpace{r: body})
		case "quoted-printable":
			r = quotedprintable.NewReader(body)
		}
		b, err := io.ReadAll(io.LimitReader(r, davobj.MaxObjectBytes+1))
		if err != nil || len(b) > davobj.MaxObjectBytes {
			return nil
		}
		return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	case strings.HasPrefix(mt, "multipart/") && depth < maxDepth && params["boundary"] != "":
		mr := multipart.NewReader(body, params["boundary"])
		for {
			*parts++
			if *parts > maxParts {
				return nil
			}
			p, err := mr.NextRawPart()
			if err != nil {
				return nil
			}
			if b := findCalendar(p.Header, p, depth+1, parts); b != nil {
				return b
			}
		}
	}
	return nil
}

// stripSpace drops line breaks and spaces from base64 text.
type stripSpace struct{ r io.Reader }

func (s *stripSpace) Read(p []byte) (int, error) {
	for {
		n, err := s.r.Read(p)
		j := 0
		for _, c := range p[:n] {
			if c != '\r' && c != '\n' && c != ' ' && c != '\t' {
				p[j] = c
				j++
			}
		}
		if j > 0 || err != nil {
			return j, err
		}
	}
}

// HandleReply applies a REPLY that arrived for mailbox box (by mail, as
// deliver hands it over) to the organiser's copy, when all of these hold
// (wiki/Groupware-Architecture.md, G5a): the UID is one of the mailbox's
// own calendars' events whose organiser is the mailbox, the replying
// attendee is listed, the message's From equals that attendee, and the
// message is From-aligned (aligned: SPF or DKIM passed for exactly the
// From domain, or it came from a mailbox here). Nothing else changes; the
// message itself is delivered as any other.
func HandleReply(ctx context.Context, st *storage.Store, dir *directory.Directory, box *config.Mailbox, cal *ical.Calendar, from string, aligned bool, now time.Time, log *slog.Logger) {
	if !aligned || cal == nil || from == "" {
		return
	}
	uid := UID(cal)
	if !davobj.ValidUID(uid) {
		return
	}
	own := Addresses(dir, box)
	objs, err := st.DAVObjectsByUID(ctx, box.StorageID, uid)
	if err != nil {
		log.Error("mail: reply to an invitation", "storage_id", box.StorageID, "err", err)
		return
	}
	for _, o := range objs {
		for try := 0; try < 2; try++ {
			err := applyTo(ctx, st, dir, box, o, cal, from, own, now)
			if !errors.Is(err, storage.ErrPrecondition) {
				if err != nil {
					log.Error("mail: reply to an invitation", "storage_id", box.StorageID, "err", err)
				}
				break
			}
			// Changed meanwhile: read it again.
			list, err := st.DAVObjectsByUID(ctx, box.StorageID, uid)
			if err != nil {
				break
			}
			found := false
			for _, n := range list {
				if n.CollectionID == o.CollectionID {
					o, found = n, true
				}
			}
			if !found {
				break
			}
		}
	}
}

func applyTo(ctx context.Context, st *storage.Store, dir *directory.Directory, box *config.Mailbox, o storage.DAVObject, reply *ical.Calendar, from string, own []string, now time.Time) error {
	data, err := st.ReadDAVObject(o)
	if errors.Is(err, storage.ErrNoObject) {
		return nil
	}
	if err != nil {
		return err
	}
	stored, err := davobj.DecodeCalendar(data)
	if err != nil {
		return nil
	}
	if org, _ := Organizer(stored); org == "" || !slices.Contains(own, org) {
		return nil
	}
	if !ApplyReply(stored, reply, from, now) {
		return nil
	}
	out := Encode(stored)
	info, _, err := davobj.ParseCalendar(out, nil)
	if err != nil {
		return nil
	}
	// The other attendees inside the organisation see the answer (G5b).
	_, _, err = st.PutDAVObject(ctx, storage.DAVCollection{ID: o.CollectionID, StorageID: o.StorageID}, o.Name, out, info,
		storage.PutCondition{IfMatch: []string{o.ETag()}, KeepScheduleTag: true}, RefreshJob(dir, box, stored, from)...)
	if errors.Is(err, storage.ErrOverQuota) {
		return nil
	}
	return err
}
