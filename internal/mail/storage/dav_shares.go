package storage

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/danielgtmn/ablage"
)

// Shares of calendars and address books (wiki/Groupware-Architecture.md,
// G4b). A share is user data: the owner of a collection shares it with
// another mailbox, read or read-write; the receiver may give it its own
// name and colour, and may remove it from its list. Whether a share is in
// effect (same organisation, both mailboxes personal) is decided by the
// caller on every request; the rows stay as they are. Shares go with
// their collection (cascade) and with the mailbox of either side.

// Limits and access levels of shares.
const (
	// MaxDAVSharesPerCollection is the most mailboxes one collection may
	// be shared with.
	MaxDAVSharesPerCollection = 100
	// MaxDAVSharesReceived is the most shares one mailbox may receive.
	MaxDAVSharesReceived = 200

	ShareRead      = "read"
	ShareReadWrite = "read-write"
)

// maxDAVSharesReceived is MaxDAVSharesReceived (a variable for tests).
var maxDAVSharesReceived = MaxDAVSharesReceived

// Errors of shares.
var (
	ErrNoShare        = errors.New("no such share")
	ErrTooManyShares  = errors.New("too many shares of the collection")
	ErrInvalidShare   = errors.New("invalid share")
	errShareCollision = errors.New("collection shared twice with one mailbox")
)

// TooManyReceivedError: the receiver has as many shares as it may have.
type TooManyReceivedError struct{ Receiver string }

func (e *TooManyReceivedError) Error() string { return "mailbox has too many shares: " + e.Receiver }

// MayNotReceiveError: a new share would not be in effect (InEffect said
// no).
type MayNotReceiveError struct{ Receiver string }

func (e *MayNotReceiveError) Error() string {
	return "mailbox may not receive this share: " + e.Receiver
}

// InEffect tells whether a share of a collection of owner with receiver
// (storage ids) counts (directory.MayShareCollection). nil: every share.
type InEffect func(owner, receiver string) bool

func (f InEffect) holds(owner, receiver string) bool { return f == nil || f(owner, receiver) }

// DAVShare is a collection shared with a mailbox.
type DAVShare struct {
	ID           string
	CollectionID string
	Owner        string // storage id of the collection's mailbox
	Receiver     string // storage id
	Access       string // ShareRead or ShareReadWrite
	DisplayName  string // the receiver's name for it, "" for the default
	Color        string // the receiver's colour for it, "" for the collection's
	Created      time.Time
}

// ReadWrite tells whether the receiver may change the collection's content.
func (sh DAVShare) ReadWrite() bool { return sh.Access == ShareReadWrite }

// DAVShareSpec is one share of SetDAVShares.
type DAVShareSpec struct {
	Receiver string
	Access   string
}

// ReceivedDAVShare is a share with the collection it names.
type ReceivedDAVShare struct {
	DAVShare
	Collection DAVCollection
}

func (r davShareRec) share() DAVShare {
	return DAVShare{ID: r.ID, CollectionID: r.CollectionID, Owner: r.Owner, Receiver: r.Receiver, Access: r.Access,
		DisplayName: r.DisplayName, Color: r.Color, Created: local(r.Created)}
}

// ValidShareAccess tells whether a is an access level of shares.
func ValidShareAccess(a string) bool { return a == ShareRead || a == ShareReadWrite }

// DAVSharesOf lists the shares of all collections of a mailbox, by
// collection and then in the order they were made.
func (s *Store) DAVSharesOf(ctx context.Context, owner string) ([]DAVShare, error) {
	if err := checkID(owner); err != nil {
		return nil, err
	}
	list, err := s.r.davShares.Find(ctx, ablage.Query{Where: ablage.Eq("owner", owner),
		OrderBy: []ablage.Order{ablage.Asc("collection_id"), ablage.Asc("created"), ablage.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]DAVShare, 0, len(list))
	for _, r := range list {
		out = append(out, r.share())
	}
	return out, nil
}

// DAVShares lists the shares of one collection of owner, in the order
// they were made.
func (s *Store) DAVShares(ctx context.Context, owner, coll string) ([]DAVShare, error) {
	if err := checkID(owner); err != nil {
		return nil, err
	}
	list, err := s.r.davShares.Find(ctx, ablage.Query{Where: ablage.And(ablage.Eq("owner", owner), ablage.Eq("collection_id", coll)),
		OrderBy: []ablage.Order{ablage.Asc("created"), ablage.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]DAVShare, 0, len(list))
	for _, r := range list {
		out = append(out, r.share())
	}
	return out, nil
}

// SetDAVShares makes specs the shares of owner's collection coll: shares
// of receivers not listed go, the access of those listed is set, new ones
// are made. The receivers' own names and colours stay. Existing shares are
// kept whether they are in effect or not; a new one must be (inEffect,
// decided in the transaction, so a share removed meanwhile is not made
// anew for a mailbox that may no longer receive: MayNotReceiveError). The
// received limit counts only the receiver's shares in effect: those it
// can see and remove.
func (s *Store) SetDAVShares(ctx context.Context, owner, coll string, specs []DAVShareSpec, inEffect InEffect) error {
	if err := checkID(owner); err != nil {
		return err
	}
	if !validCollID(coll) {
		return ErrNoCollection
	}
	if len(specs) > MaxDAVSharesPerCollection {
		return ErrTooManyShares
	}
	want := map[string]string{}
	for _, sp := range specs {
		if checkID(sp.Receiver) != nil || sp.Receiver == owner || !ValidShareAccess(sp.Access) {
			return ErrInvalidShare
		}
		if _, dup := want[sp.Receiver]; dup {
			return errShareCollision
		}
		want[sp.Receiver] = sp.Access
	}
	return s.write(ctx, func(tx *repos, _ *changes) error {
		// The scheduling inbox is never shared.
		n, err := tx.davCollections.Count(ctx, ablage.And(ablage.Eq("id", coll), ablage.Eq("storage_id", owner), ablage.Ne("kind", KindScheduleInbox)))
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNoCollection
		}
		have, err := tx.davShares.Find(ctx, ablage.Query{Where: ablage.Eq("collection_id", coll)})
		if err != nil {
			return err
		}
		had := map[string]bool{}
		for _, r := range have {
			access, keep := want[r.Receiver]
			switch {
			case !keep:
				if err := tx.davShares.Delete(ctx, r.ID); err != nil {
					return err
				}
			case access != r.Access:
				if err := tx.davShares.Patch(ctx, r.ID, ablage.Row{"access": access}); err != nil {
					return err
				}
			}
			had[r.Receiver] = true
		}
		var added []string
		for rcv := range want {
			if !had[rcv] {
				added = append(added, rcv)
			}
		}
		slices.Sort(added)
		now := sec(s.now())
		for _, rcv := range added {
			if !inEffect.holds(owner, rcv) {
				return &MayNotReceiveError{Receiver: rcv}
			}
			byOwner, err := tx.davShares.Aggregate(ctx, ablage.Aggregation{Where: ablage.Eq("receiver", rcv), GroupBy: []string{"owner"},
				Values: []ablage.Agg{ablage.CountAll("n")}})
			if err != nil {
				return err
			}
			var n int64
			for _, row := range byOwner {
				if inEffect.holds(row["owner"].(string), rcv) {
					n += row["n"].(int64)
				}
			}
			if n >= int64(maxDAVSharesReceived) {
				return &TooManyReceivedError{Receiver: rcv}
			}
			if err := tx.davShares.Create(ctx, &davShareRec{CollectionID: coll, Owner: owner, Receiver: rcv, Access: want[rcv], Created: now}); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReceivedDAVShares lists the shares a mailbox received with their
// collections, by collection kind and then in the order they were made.
func (s *Store) ReceivedDAVShares(ctx context.Context, receiver string) ([]ReceivedDAVShare, error) {
	if err := checkID(receiver); err != nil {
		return nil, err
	}
	epoch, err := s.davEpoch(ctx)
	if err != nil {
		return nil, err
	}
	var out []ReceivedDAVShare
	err = s.read(ctx, func(tx *repos) error {
		list, err := tx.davShares.Find(ctx, ablage.Query{Where: ablage.Eq("receiver", receiver), OrderBy: []ablage.Order{ablage.Asc("created"), ablage.Asc("id")}})
		if err != nil || len(list) == 0 {
			return err
		}
		ids := make([]string, len(list))
		for i, r := range list {
			ids[i] = r.CollectionID
		}
		colls, err := tx.davCollections.Find(ctx, ablage.Query{Where: ablage.In("id", ids...)})
		if err != nil {
			return err
		}
		by := map[string]davCollectionRec{}
		for _, c := range colls {
			by[c.ID] = c
		}
		for _, r := range list {
			c, ok := by[r.CollectionID]
			if !ok {
				continue
			}
			out = append(out, ReceivedDAVShare{DAVShare: r.share(), Collection: c.collection(epoch)})
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b ReceivedDAVShare) int { return strings.Compare(a.Collection.Kind, b.Collection.Kind) })
	return out, err
}

// ReceivedDAVShare returns one share a mailbox received, with its
// collection.
func (s *Store) ReceivedDAVShare(ctx context.Context, receiver, id string) (ReceivedDAVShare, error) {
	if err := checkID(receiver); err != nil {
		return ReceivedDAVShare{}, err
	}
	if !validCollID(id) {
		return ReceivedDAVShare{}, ErrNoShare
	}
	epoch, err := s.davEpoch(ctx)
	if err != nil {
		return ReceivedDAVShare{}, err
	}
	var out ReceivedDAVShare
	err = s.read(ctx, func(tx *repos) error {
		r, err := tx.davShares.First(ctx, ablage.Query{Where: ablage.And(ablage.Eq("id", id), ablage.Eq("receiver", receiver))})
		if errors.Is(err, ablage.ErrNotFound) {
			return ErrNoShare
		} else if err != nil {
			return err
		}
		c, err := tx.davCollections.Get(ctx, r.CollectionID)
		if errors.Is(err, ablage.ErrNotFound) {
			return ErrNoShare
		} else if err != nil {
			return err
		}
		out = ReceivedDAVShare{DAVShare: r.share(), Collection: c.collection(epoch)}
		return nil
	})
	return out, err
}

// DeleteReceivedDAVShare removes a share from the receiver's list; the
// collection stays.
func (s *Store) DeleteReceivedDAVShare(ctx context.Context, receiver, id string) error {
	if err := checkID(receiver); err != nil {
		return err
	}
	if !validCollID(id) {
		return ErrNoShare
	}
	return s.write(ctx, func(tx *repos, _ *changes) error {
		n, err := tx.davShares.DeleteWhere(ctx, ablage.And(ablage.Eq("id", id), ablage.Eq("receiver", receiver)))
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNoShare
		}
		return nil
	})
}

// UpdateReceivedDAVShare sets the receiver's own name or colour of a
// share; nil fields stay, "" means the default.
func (s *Store) UpdateReceivedDAVShare(ctx context.Context, receiver, id string, displayName, color *string) error {
	if err := checkID(receiver); err != nil {
		return err
	}
	if !validCollID(id) {
		return ErrNoShare
	}
	set := ablage.Row{}
	if displayName != nil {
		set["display_name"] = *displayName
	}
	if color != nil {
		set["color"] = *color
	}
	return s.write(ctx, func(tx *repos, _ *changes) error {
		where := ablage.And(ablage.Eq("id", id), ablage.Eq("receiver", receiver))
		n, err := tx.davShares.Count(ctx, where)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNoShare
		}
		if len(set) == 0 {
			return nil
		}
		_, err = tx.davShares.UpdateWhere(ctx, where, set)
		return err
	})
}

// deleteDAVShares removes the shares a mailbox made or received, in
// DeleteMailbox's transaction.
func deleteDAVShares(ctx context.Context, tx *repos, id string) error {
	if _, err := tx.davShares.DeleteWhere(ctx, ablage.Eq("owner", id)); err != nil {
		return err
	}
	_, err := tx.davShares.DeleteWhere(ctx, ablage.Eq("receiver", id))
	return err
}
