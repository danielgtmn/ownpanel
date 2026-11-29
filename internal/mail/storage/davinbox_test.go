package storage

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
)

func addItem(t *testing.T, s *Store, id, name, uid string) error {
	t.Helper()
	data := davEvent(uid)
	info, _, err := davobj.ParseCalendar(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s.AddDAVInboxItem(context.Background(), id, name, data, info)
}

// TestInboxIsNoCalendar: the scheduling inbox stays out of everything that
// treats collections as calendars.
func TestInboxIsNoCalendar(t *testing.T) {
	ctx := context.Background()
	s := open(t, t.TempDir(), 0)
	c := defaultCalendar(t, s, idA)
	putEvent(t, s, c, "e.ics", "ev-1")
	// Two notices of the same event: the UID does not clash.
	if err := addItem(t, s, idA, "j1-0.ics", "ev-1"); err != nil {
		t.Fatal(err)
	}
	if err := addItem(t, s, idA, "j2-0.ics", "ev-1"); err != nil {
		t.Fatal(err)
	}
	inbox, err := s.DAVInbox(ctx, idA)
	if err != nil || inbox.Kind != KindScheduleInbox {
		t.Fatalf("inbox %+v %v", inbox, err)
	}
	if objs, _ := s.DAVObjects(ctx, inbox, 0, 0); len(objs) != 2 || objs[0].ScheduleTag() != "" {
		t.Fatalf("items %+v", objs)
	}
	if objs, err := s.DAVObjectsByUID(ctx, idA, "ev-1"); err != nil || len(objs) != 1 || objs[0].CollectionID != c.ID {
		t.Fatalf("by UID %+v %v", objs, err)
	}
	all, err := s.DAVCollections(ctx, idA, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range all {
		if x.Kind == KindScheduleInbox {
			t.Fatal("the inbox is listed with the calendars")
		}
	}
	if cals, _ := s.DAVCollections(ctx, idA, davobj.Calendar); len(cals) != 1 {
		t.Fatalf("calendars %+v", cals)
	}
	if err := s.SetDAVShares(ctx, idA, inbox.ID, []DAVShareSpec{{Receiver: idB, Access: ShareRead}}, nil); !errors.Is(err, ErrNoCollection) {
		t.Fatalf("shared the inbox: %v", err)
	}
	if err := s.DeleteDAVCollection(ctx, idA, inbox.ID); !errors.Is(err, ErrNoCollection) {
		t.Fatalf("deleted the inbox: %v", err)
	}
	// The inbox does not count against the collection limit.
	for i := len(all); i < MaxDAVCollections; i++ {
		if _, err := s.CreateDAVCollection(ctx, idA, DAVCollection{Kind: davobj.Calendar, Name: "c" + strconv.Itoa(i)}); err != nil {
			t.Fatalf("calendar %d: %v", i, err)
		}
	}
	if _, err := s.CreateDAVCollection(ctx, idA, DAVCollection{Kind: davobj.Calendar, Name: "one-more"}); !errors.Is(err, ErrTooManyCollections) {
		t.Fatalf("limit: %v", err)
	}
	// Nobody creates an inbox by hand.
	if _, err := s.CreateDAVCollection(ctx, idB, DAVCollection{Kind: KindScheduleInbox, Name: "x"}); !errors.Is(err, ErrInvalidDAVName) {
		t.Fatalf("created an inbox: %v", err)
	}
}

// TestInboxItemsIdempotent: an item is written once per name, also after
// the person deleted it; it counts against the quota.
func TestInboxItemsIdempotent(t *testing.T) {
	ctx := context.Background()
	s := open(t, t.TempDir(), 0)
	if err := addItem(t, s, idA, "j1-0.ics", "ev"); err != nil {
		t.Fatal(err)
	}
	inbox, _ := s.DAVInbox(ctx, idA)
	before, _ := s.DAVObject(ctx, inbox, "j1-0.ics")
	if err := addItem(t, s, idA, "j1-0.ics", "ev"); err != nil {
		t.Fatal(err)
	}
	inbox, _ = s.DAVInbox(ctx, idA)
	if after, _ := s.DAVObject(ctx, inbox, "j1-0.ics"); after.ETag() != before.ETag() {
		t.Fatal("the item was written again")
	}
	if u, _ := s.DAVUsage(ctx, idA); u < before.Size+DAVObjectOverhead {
		t.Fatalf("usage %d", u)
	}
	if err := s.DeleteDAVObject(ctx, inbox, "j1-0.ics", PutCondition{}); err != nil {
		t.Fatal(err)
	}
	if err := addItem(t, s, idA, "j1-0.ics", "ev"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DAVObject(ctx, inbox, "j1-0.ics"); !errors.Is(err, ErrNoObject) {
		t.Fatalf("a deleted item came back: %v", err)
	}
	full := open(t, t.TempDir(), 600)
	if err := addItem(t, full, idA, "j1-0.ics", "ev"); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("full mailbox: %v", err)
	}
}

// TestInboxBounded: at most MaxInboxItems, none older than InboxRetention.
func TestInboxBounded(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	s, err := Open(t.TempDir(), Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := 0; i < MaxInboxItems+3; i++ {
		if err := addItem(t, s, idA, "i"+strconv.Itoa(i)+".ics", "ev"); err != nil {
			t.Fatal(err)
		}
	}
	inbox, _ := s.DAVInbox(ctx, idA)
	objs, _ := s.DAVObjects(ctx, inbox, 0, 0)
	if len(objs) != MaxInboxItems {
		t.Fatalf("%d items", len(objs))
	}
	if _, err := s.DAVObject(ctx, inbox, "i0.ics"); !errors.Is(err, ErrNoObject) {
		t.Fatal("the oldest item stayed")
	}
	now = now.Add(InboxRetention + time.Hour)
	if err := addItem(t, s, idA, "new.ics", "ev"); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneDAVInboxes(ctx); err != nil {
		t.Fatal(err)
	}
	if objs, _ := s.DAVObjects(ctx, inbox, 0, 0); len(objs) != 1 || objs[0].Name != "new.ics" {
		t.Fatalf("after pruning: %+v", objs)
	}
}

// TestPrefsKeepEachOther: changing one setting keeps the others.
func TestPrefsKeepEachOther(t *testing.T) {
	ctx := context.Background()
	s := open(t, t.TempDir(), 0)
	if on, err := s.InvitationMail(ctx, idA); err != nil || !on {
		t.Fatalf("default %v %v", on, err)
	}
	if err := s.SetInvitationMail(ctx, idA, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetScheduleDefault(ctx, idA, "coll1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetFreeBusyHidden(ctx, idA, true); err != nil {
		t.Fatal(err)
	}
	on, _ := s.InvitationMail(ctx, idA)
	def, _ := s.ScheduleDefault(ctx, idA)
	hidden, _ := s.FreeBusyHidden(ctx, idA)
	if on || def != "coll1" || !hidden {
		t.Fatalf("on %v default %q hidden %v", on, def, hidden)
	}
}
