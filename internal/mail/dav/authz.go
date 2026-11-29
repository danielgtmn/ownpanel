package dav

import (
	"context"
	"errors"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Privileges are what the signed-in mailbox may do with a collection or
// home (RFC 3744 privileges, as current-user-privilege-set reports them).
type Privileges uint8

const (
	PrivRead Privileges = 1 << iota
	// PrivWriteContent: create, change and delete objects.
	PrivWriteContent
	// PrivWriteProperties: change the collection's name, colour,
	// description (on a received collection: the receiver's own name and
	// colour).
	PrivWriteProperties
	// PrivBind and PrivUnbind: create and delete collections (homes) or
	// objects.
	PrivBind
	PrivUnbind
	// PrivOwner: everything else an owner may do (delete the collection
	// itself); reported only as part of DAV:all.
	PrivOwner

	PrivNone      Privileges = 0
	PrivReadWrite            = PrivRead | PrivWriteContent | PrivWriteProperties | PrivBind | PrivUnbind
	PrivAll                  = PrivReadWrite | PrivOwner
)

// Has tells whether all of q are in p.
func (p Privileges) Has(q Privileges) bool { return p&q == q }

// SharedPrefix starts the names of collections of others in a home: a
// received share is shared~<share id>, a collection of a shared mailbox
// shared~<storage id>~<name>. New collections may not start with it.
const SharedPrefix = "shared~"

// View is a collection as the signed-in mailbox sees it in its home: the
// view name is the URL segment in that home, while the data and quota are
// those of Owner. Every href is built from the view, every write goes to
// Coll (Owner's storage).
type View struct {
	// Name is the collection's segment in the signed-in mailbox's home.
	Name  string
	Owner *config.Mailbox
	Coll  storage.DAVCollection
	Privs Privileges
	// Share is set for a received share.
	Share *storage.DAVShare
	// Team is set for a collection of a shared mailbox, seen through a
	// grant.
	Team bool
}

// Own tells whether the collection is the signed-in mailbox's own.
func (v View) Own() bool { return v.Share == nil && !v.Team }

// Authorizer decides which collections a signed-in mailbox sees in its
// homes and what it may do with them, on every request. Homes are only
// ever the mailbox's own; collections of others appear inside them.
type Authorizer interface {
	// Collection resolves the collection of kind (davobj.Calendar or
	// davobj.AddressBook) named name in user's home; ok false when there
	// is none it may see.
	Collection(ctx context.Context, st *storage.Store, dir *directory.Directory, user *config.Mailbox, kind, name string) (v View, ok bool, err error)
	// List lists the collections of kind in user's home: its own, those
	// shared with it, and those of shared mailboxes it may read.
	List(ctx context.Context, st *storage.Store, dir *directory.Directory, user *config.Mailbox, kind string) ([]View, error)
}

// Shares is the Authorizer of G4b: a mailbox has every privilege on its
// own collections, read or read-write on the collections shared with it
// while the share is in effect (directory.MayShareCollection), and on the
// collections of shared mailboxes it holds Read or Write on.
type Shares struct{}

func sharePrivileges(sh storage.DAVShare) Privileges {
	if sh.ReadWrite() {
		return PrivReadWrite
	}
	return PrivRead
}

func grantPrivileges(r config.Rights) Privileges {
	switch {
	case r.Has(config.Write):
		return PrivReadWrite
	case r.Has(config.Read):
		return PrivRead
	}
	return PrivNone
}

// ShareName is the view name of a received share.
func ShareName(shareID string) string { return SharedPrefix + shareID }

// TeamName is the view name of a collection of a shared mailbox.
func TeamName(owner, name string) string { return SharedPrefix + owner + "~" + name }

func (Shares) Collection(ctx context.Context, st *storage.Store, dir *directory.Directory, user *config.Mailbox, kind, name string) (View, bool, error) {
	if rest, ok := strings.CutPrefix(name, SharedPrefix); ok {
		v, ok, err := sharedView(ctx, st, dir, user, kind, name, rest)
		if err != nil || ok {
			return v, ok, err
		}
		// An own collection of such a name from before G4b.
	}
	c, err := st.DAVCollection(ctx, user.StorageID, kind, name)
	if errors.Is(err, storage.ErrNoCollection) {
		return View{}, false, nil
	}
	if err != nil {
		return View{}, false, err
	}
	return View{Name: name, Owner: user, Coll: c, Privs: PrivAll}, true, nil
}

func sharedView(ctx context.Context, st *storage.Store, dir *directory.Directory, user *config.Mailbox, kind, name, rest string) (View, bool, error) {
	if owner, cname, ok := strings.Cut(rest, "~"); ok {
		m, privs := teamOwner(dir, user, owner)
		if m == nil {
			return View{}, false, nil
		}
		if err := st.EnsureDefaultDAVCollections(ctx, m.StorageID); err != nil {
			return View{}, false, err
		}
		c, err := st.DAVCollection(ctx, m.StorageID, kind, cname)
		if errors.Is(err, storage.ErrNoCollection) {
			return View{}, false, nil
		}
		if err != nil {
			return View{}, false, err
		}
		return View{Name: name, Owner: m, Coll: c, Privs: privs, Team: true}, true, nil
	}
	sh, err := st.ReceivedDAVShare(ctx, user.StorageID, rest)
	if errors.Is(err, storage.ErrNoShare) {
		return View{}, false, nil
	}
	if err != nil {
		return View{}, false, err
	}
	if sh.Collection.Kind != kind || !dir.MayShareCollection(sh.Owner, user.StorageID) {
		return View{}, false, nil
	}
	m, _ := dir.MailboxByStorageID(sh.Owner)
	share := sh.DAVShare
	return View{Name: name, Owner: m, Coll: sh.Collection, Privs: sharePrivileges(share), Share: &share}, true, nil
}

// teamOwner returns the shared mailbox with storage id owner and user's
// privileges on its collections, or nil.
func teamOwner(dir *directory.Directory, user *config.Mailbox, owner string) (*config.Mailbox, Privileges) {
	if !config.ValidStorageID(owner) {
		return nil, PrivNone
	}
	m, ok := dir.MailboxByStorageID(owner)
	if !ok || !m.NoSignIn() {
		return nil, PrivNone
	}
	privs := grantPrivileges(dir.Rights(owner, user.StorageID))
	if privs == PrivNone {
		return nil, PrivNone
	}
	return m, privs
}

func (Shares) List(ctx context.Context, st *storage.Store, dir *directory.Directory, user *config.Mailbox, kind string) ([]View, error) {
	own, err := st.DAVCollections(ctx, user.StorageID, kind)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(own))
	for _, c := range own {
		out = append(out, View{Name: c.Name, Owner: user, Coll: c, Privs: PrivAll})
	}
	received, err := st.ReceivedDAVShares(ctx, user.StorageID)
	if err != nil {
		return nil, err
	}
	for _, sh := range received {
		if sh.Collection.Kind != kind || !dir.MayShareCollection(sh.Owner, user.StorageID) {
			continue
		}
		m, _ := dir.MailboxByStorageID(sh.Owner)
		share := sh.DAVShare
		out = append(out, View{Name: ShareName(sh.ID), Owner: m, Coll: sh.Collection, Privs: sharePrivileges(share), Share: &share})
	}
	for _, a := range dir.Access(user.StorageID) {
		m, privs := teamOwner(dir, user, a.Mailbox.StorageID)
		if m == nil {
			continue
		}
		if err := st.EnsureDefaultDAVCollections(ctx, m.StorageID); err != nil {
			return nil, err
		}
		colls, err := st.DAVCollections(ctx, m.StorageID, kind)
		if err != nil {
			return nil, err
		}
		for _, c := range colls {
			out = append(out, View{Name: TeamName(m.StorageID, c.Name), Owner: m, Coll: c, Privs: privs, Team: true})
		}
	}
	return out, nil
}

// ownerLabel is how the owner of a collection of others is named.
func ownerLabel(m *config.Mailbox) string {
	if m.DisplayName != "" {
		return m.DisplayName
	}
	return m.Address
}

// collName is a collection's own display name.
func collName(c storage.DAVCollection) string {
	if c.DisplayName != "" {
		return c.DisplayName
	}
	return c.Name
}

// DisplayName is the view's name: the receiver's own one for a share, else
// the collection's, followed by its owner for collections of others.
func (v View) DisplayName() string {
	if v.Share != nil && v.Share.DisplayName != "" {
		return v.Share.DisplayName
	}
	if v.Own() {
		return collName(v.Coll)
	}
	return collName(v.Coll) + v.ownerSuffix()
}

func (v View) ownerSuffix() string { return " (" + ownerLabel(v.Owner) + ")" }

// Color is the view's colour: the receiver's own one for a share, else the
// collection's.
func (v View) Color() string {
	if v.Share != nil && v.Share.Color != "" {
		return v.Share.Color
	}
	return v.Coll.Color
}
