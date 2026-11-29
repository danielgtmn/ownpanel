package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
)

// Shares not in effect neither count towards the receiver's limit nor
// may be made anew; kept ones stay.
func TestDAVSharesInEffect(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer func(v int) { maxDAVSharesReceived = v }(maxDAVSharesReceived)
	maxDAVSharesReceived = 2
	ca := defaultCalendar(t, s, idA)
	cb := defaultCalendar(t, s, idB)
	bookB, err := s.DAVCollection(ctx, idB, davobj.AddressBook, DefaultAddressBook)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDAVShares(ctx, idA, ca.ID, []DAVShareSpec{{Receiver: idC, Access: ShareRead}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDAVShares(ctx, idB, cb.ID, []DAVShareSpec{{Receiver: idC, Access: ShareRead}}, nil); err != nil {
		t.Fatal(err)
	}
	// A's share with C is no longer in effect (C moved to another
	// organisation, say).
	notFromA := InEffect(func(owner, _ string) bool { return owner != idA })
	// C has one share in effect, so one more fits.
	if err := s.SetDAVShares(ctx, idB, bookB.ID, []DAVShareSpec{{Receiver: idC, Access: ShareRead}}, notFromA); err != nil {
		t.Fatalf("the limit counted a share not in effect: %v", err)
	}
	// A keeps its share with C while it is not in effect, also with
	// another access ...
	if err := s.SetDAVShares(ctx, idA, ca.ID, []DAVShareSpec{{Receiver: idC, Access: ShareReadWrite}}, notFromA); err != nil {
		t.Fatal(err)
	}
	// ... but once removed (by a request that came first), it is not
	// made anew.
	if err := s.SetDAVShares(ctx, idA, ca.ID, nil, notFromA); err != nil {
		t.Fatal(err)
	}
	var mayNot *MayNotReceiveError
	if err := s.SetDAVShares(ctx, idA, ca.ID, []DAVShareSpec{{Receiver: idC, Access: ShareRead}}, notFromA); !errors.As(err, &mayNot) || mayNot.Receiver != idC {
		t.Fatalf("a share not in effect was made anew: %v", err)
	}
	if l, _ := s.DAVShares(ctx, idA, ca.ID); len(l) != 0 {
		t.Fatalf("shares %+v", l)
	}
}
