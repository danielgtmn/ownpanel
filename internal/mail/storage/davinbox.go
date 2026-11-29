package storage

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtmn/ablage"

	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
)

// The scheduling inbox of a mailbox (RFC 6638 section 2.2,
// wiki/Groupware-Architecture.md G5b-1b): a collection of its own kind
// that holds notices of what scheduling between mailboxes did (an
// invitation, a change or a cancellation that reached the person's
// calendar, an answer that reached the organiser's). The calendars already
// hold the result; programs may show the notices and delete them. The
// inbox counts towards the quota like any collection but is no calendar:
// DAVCollections(…, ""), DAVObjectsByUID, the collection limit, sharing
// and DeleteDAVCollection leave it out.
//
// An item's index UID is its name: one event has many notices.

// KindScheduleInbox is the kind of the scheduling inbox collection.
const KindScheduleInbox = "schedule-inbox"

// inboxName is the name of the inbox collection (unique per kind).
const inboxName = "inbox"

// Limits of the scheduling inbox.
const (
	// MaxInboxItems are kept per inbox; the oldest go first.
	MaxInboxItems = 200
	// InboxRetention is how long an item is kept.
	InboxRetention = 30 * 24 * time.Hour
)

// EnsureDAVInbox returns the mailbox's scheduling inbox, creating it the
// first time.
func (s *Store) EnsureDAVInbox(ctx context.Context, id string) (DAVCollection, error) {
	c, err := s.DAVInbox(ctx, id)
	if !errors.Is(err, ErrNoCollection) {
		return c, err
	}
	err = s.write(ctx, func(tx *repos, _ *changes) error {
		r := davCollectionRec{StorageID: id, Kind: KindScheduleInbox, Name: inboxName, DisplayName: "Inbox", Created: sec(s.now())}
		err := tx.davCollections.Create(ctx, &r)
		if errors.Is(err, ablage.ErrDuplicate) {
			return nil
		}
		return err
	})
	if err != nil {
		return DAVCollection{}, err
	}
	return s.DAVInbox(ctx, id)
}

// DAVInbox returns the mailbox's scheduling inbox (ErrNoCollection when
// it has none yet).
func (s *Store) DAVInbox(ctx context.Context, id string) (DAVCollection, error) {
	return s.DAVCollection(ctx, id, KindScheduleInbox, inboxName)
}

// AddDAVInboxItem puts an item (data, an iTIP message described by info)
// under name into the mailbox's scheduling inbox. It is idempotent: a name
// stored before, also one deleted since, is not written again, so a
// scheduling job tried again never doubles a notice. A full mailbox gives
// ErrOverQuota. Beyond MaxInboxItems the oldest items go.
func (s *Store) AddDAVInboxItem(ctx context.Context, id, name string, data []byte, info davobj.Info) error {
	if err := checkID(id); err != nil {
		return err
	}
	c, err := s.EnsureDAVInbox(ctx, id)
	if err != nil {
		return err
	}
	gone, err := s.r.davDeletions.Count(ctx, ablage.And(ablage.Eq("collection_id", c.ID), ablage.Eq("name", name)))
	if err != nil || gone > 0 {
		return err
	}
	info.UID, info.Scheduling = name, false
	_, _, err = s.PutDAVObject(ctx, c, name, data, info, PutCondition{IfNoneMatch: []string{"*"}})
	if errors.Is(err, ErrPrecondition) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.trimInbox(ctx, c, time.Time{})
}

// trimInbox deletes the items of inbox c beyond MaxInboxItems (the oldest)
// and those older than before (unless zero).
func (s *Store) trimInbox(ctx context.Context, c DAVCollection, before time.Time) error {
	list, err := s.r.davObjects.Find(ctx, ablage.Query{Where: ablage.Eq("collection_id", c.ID), OrderBy: []ablage.Order{ablage.Desc("seq")}})
	if err != nil {
		return err
	}
	for i, o := range list {
		if i < MaxInboxItems && (before.IsZero() || !o.Modified.Before(before)) {
			continue
		}
		if err := s.DeleteDAVObject(ctx, c, o.Name, PutCondition{}); err != nil && !errors.Is(err, ErrNoObject) {
			return err
		}
	}
	return nil
}

// PruneDAVInboxes deletes the items of every scheduling inbox older than
// InboxRetention.
func (s *Store) PruneDAVInboxes(ctx context.Context) error {
	epoch, err := s.davEpoch(ctx)
	if err != nil {
		return err
	}
	cutoff := sec(s.now().Add(-InboxRetention))
	colls, err := s.r.davCollections.Find(ctx, ablage.Query{Where: ablage.Eq("kind", KindScheduleInbox)})
	if err != nil {
		return err
	}
	for _, r := range colls {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := s.r.davObjects.Count(ctx, ablage.And(ablage.Eq("collection_id", r.ID), ablage.Lt("modified", cutoff)))
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		if err := s.trimInbox(ctx, r.collection(epoch), cutoff); err != nil {
			return err
		}
	}
	return nil
}
