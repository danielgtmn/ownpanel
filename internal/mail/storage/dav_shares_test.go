package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/danielgtmn/ablage"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
)

const idC = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"

func TestDAVShares(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := defaultCalendar(t, s, idA)
	if err := s.SetDAVShares(ctx, idA, c.ID, []DAVShareSpec{{Receiver: idB, Access: ShareRead}, {Receiver: idC, Access: ShareReadWrite}}, nil); err != nil {
		t.Fatal(err)
	}
	list, err := s.DAVShares(ctx, idA, c.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("%v %v", list, err)
	}
	// Invalid input.
	for _, specs := range [][]DAVShareSpec{
		{{Receiver: idA, Access: ShareRead}},
		{{Receiver: idB, Access: "all"}},
		{{Receiver: idB, Access: ShareRead}, {Receiver: idB, Access: ShareReadWrite}},
	} {
		if err := s.SetDAVShares(ctx, idA, c.ID, specs, nil); err == nil {
			t.Fatalf("accepted %v", specs)
		}
	}
	if err := s.SetDAVShares(ctx, idB, c.ID, nil, nil); !errors.Is(err, ErrNoCollection) {
		t.Fatalf("another mailbox's collection: %v", err)
	}

	// The receiver's own name stays when the access changes.
	rcv, err := s.ReceivedDAVShares(ctx, idB)
	if err != nil || len(rcv) != 1 || rcv[0].Collection.ID != c.ID || rcv[0].Access != ShareRead {
		t.Fatalf("received %+v %v", rcv, err)
	}
	name := "Team"
	if err := s.UpdateReceivedDAVShare(ctx, idB, rcv[0].ID, &name, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateReceivedDAVShare(ctx, idC, rcv[0].ID, &name, nil); !errors.Is(err, ErrNoShare) {
		t.Fatalf("someone else's share: %v", err)
	}
	if err := s.SetDAVShares(ctx, idA, c.ID, []DAVShareSpec{{Receiver: idB, Access: ShareReadWrite}}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReceivedDAVShare(ctx, idB, rcv[0].ID)
	if err != nil || got.DisplayName != "Team" || !got.ReadWrite() {
		t.Fatalf("%+v %v", got, err)
	}
	if l, _ := s.ReceivedDAVShares(ctx, idC); len(l) != 0 {
		t.Fatalf("removed share still received: %+v", l)
	}

	// The receiver removes it from its list; the collection stays.
	if err := s.DeleteReceivedDAVShare(ctx, idA, got.ID); !errors.Is(err, ErrNoShare) {
		t.Fatalf("the owner removed it as receiver: %v", err)
	}
	if err := s.DeleteReceivedDAVShare(ctx, idB, got.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DAVCollection(ctx, idA, davobj.Calendar, DefaultCalendar); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.DAVShares(ctx, idA, c.ID); len(l) != 0 {
		t.Fatalf("shares after removal: %+v", l)
	}

	// Deleting the collection deletes its shares.
	if err := s.SetDAVShares(ctx, idA, c.ID, []DAVShareSpec{{Receiver: idB, Access: ShareRead}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDAVCollection(ctx, idA, c.ID); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.ReceivedDAVShares(ctx, idB); len(l) != 0 {
		t.Fatalf("shares of a deleted collection: %+v", l)
	}
	if n, _ := s.r.davShares.Count(ctx, ablage.Ne("id", "")); n != 0 {
		t.Fatalf("%d share rows left", n)
	}

	// Deleting a mailbox deletes the shares it made and received.
	ca := defaultCalendar(t, s, idA)
	cb := defaultCalendar(t, s, idB)
	if err := s.SetDAVShares(ctx, idA, ca.ID, []DAVShareSpec{{Receiver: idB, Access: ShareRead}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDAVShares(ctx, idB, cb.ID, []DAVShareSpec{{Receiver: idA, Access: ShareRead}, {Receiver: idC, Access: ShareRead}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMailbox(ctx, idA); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.ReceivedDAVShares(ctx, idB); len(l) != 0 {
		t.Fatalf("share of a deleted mailbox: %+v", l)
	}
	if l, _ := s.DAVShares(ctx, idB, cb.ID); len(l) != 1 || l[0].Receiver != idC {
		t.Fatalf("shares with a deleted mailbox: %+v", l)
	}
}

func TestDAVShareLimits(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := defaultCalendar(t, s, idA)
	many := make([]DAVShareSpec, MaxDAVSharesPerCollection+1)
	for i := range many {
		many[i] = DAVShareSpec{Receiver: hexID(i + 1), Access: ShareRead}
	}
	if err := s.SetDAVShares(ctx, idA, c.ID, many, nil); !errors.Is(err, ErrTooManyShares) {
		t.Fatalf("101 shares: %v", err)
	}
	if err := s.SetDAVShares(ctx, idA, c.ID, many[:MaxDAVSharesPerCollection], nil); err != nil {
		t.Fatal(err)
	}
	// A receiver with as many shares as it may have gets no more.
	defer func(v int) { maxDAVSharesReceived = v }(maxDAVSharesReceived)
	maxDAVSharesReceived = 2
	cb := defaultCalendar(t, s, idB)
	if err := s.SetDAVShares(ctx, idB, cb.ID, []DAVShareSpec{{Receiver: hexID(1), Access: ShareRead}}, nil); err != nil {
		t.Fatal(err)
	}
	book, err := s.DAVCollection(ctx, idB, davobj.AddressBook, DefaultAddressBook)
	if err != nil {
		t.Fatal(err)
	}
	var tooMany *TooManyReceivedError
	if err := s.SetDAVShares(ctx, idB, book.ID, []DAVShareSpec{{Receiver: hexID(1), Access: ShareRead}}, nil); !errors.As(err, &tooMany) || tooMany.Receiver != hexID(1) {
		t.Fatalf("third share received: %v", err)
	}
	// Changing existing ones is fine.
	if err := s.SetDAVShares(ctx, idB, cb.ID, []DAVShareSpec{{Receiver: hexID(1), Access: ShareReadWrite}}, nil); err != nil {
		t.Fatal(err)
	}
}

func hexID(i int) string {
	const digits = "0123456789abcdef"
	b := []byte("00000000000000000000000000000000")
	for p := len(b) - 1; i > 0; p-- {
		b[p] = digits[i%16]
		i /= 16
	}
	return string(b)
}
