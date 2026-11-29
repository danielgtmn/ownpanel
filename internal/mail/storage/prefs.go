package storage

import (
	"context"
	"errors"

	"github.com/danielgtmn/ablage"
)

// FreeBusyHidden tells whether the mailbox's person turned off showing
// others in the organisation when they are busy (G5a); off by default.
func (s *Store) FreeBusyHidden(ctx context.Context, id string) (bool, error) {
	if err := checkID(id); err != nil {
		return false, err
	}
	r, err := s.r.accountPrefs.Get(ctx, id)
	if errors.Is(err, ablage.ErrNotFound) {
		return false, nil
	}
	return r.FreeBusyHidden, err
}

// SetFreeBusyHidden sets whether others in the organisation may not see
// when the mailbox's person is busy.
func (s *Store) SetFreeBusyHidden(ctx context.Context, id string, hidden bool) error {
	if err := checkID(id); err != nil {
		return err
	}
	return s.write(ctx, func(tx *repos, _ *changes) error {
		return tx.accountPrefs.Upsert(ctx, &accountPrefRec{ID: id, FreeBusyHidden: hidden})
	})
}
