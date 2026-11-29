package client

import (
	"context"
	"slices"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// group is the messages of one folder that a call names.
type group struct {
	t      target
	folder storage.Folder
	uids   []uint32
	ids    map[uint32]string // uid → the id as given
}

// Result tells what a change did with each id.
type Result struct {
	// Done are the ids changed; for copies and moves Moved maps them to
	// their new ids.
	Done     []string
	Moved    map[string]string
	NotFound []string
	// Flags are the flags afterwards (SetFlags), by id.
	Flags map[string][]string
}

func newResult() Result {
	return Result{Done: []string{}, NotFound: []string{}}
}

// groups sorts ids into folders. Ids of mailboxes or folders the caller
// cannot see, or of folders whose UIDVALIDITY changed, are not found.
func (c *Client) groups(ctx context.Context, ids []string, res *Result) ([]*group, error) {
	if len(ids) == 0 {
		return nil, invalid("give at least one message id")
	}
	if len(ids) > MaxIDs {
		return nil, invalid("at most %d message ids per call", MaxIDs)
	}
	var out []*group
	byKey := map[string]*group{}
	folders := map[string][]storage.Folder{}
	targets := map[string]*target{}
	for _, s := range ids {
		id, err := ParseID(s)
		if err != nil {
			return nil, err
		}
		t, ok := targets[id.Mailbox]
		if !ok {
			tt, _, err := c.resolve(id.Mailbox)
			if err == nil {
				t = &tt
			} else if err != ErrNotFound {
				return nil, err
			}
			targets[id.Mailbox] = t
		}
		if t == nil {
			res.NotFound = append(res.NotFound, s)
			continue
		}
		list, ok := folders[t.sid()]
		if !ok {
			var err error
			if list, err = c.b.Store().ListFolders(ctx, t.sid()); err != nil {
				return nil, storeErr(err)
			}
			folders[t.sid()] = list
		}
		i := slices.IndexFunc(list, func(f storage.Folder) bool { return f.Name == id.Folder })
		if i < 0 || list[i].UIDValidity != id.UIDValidity {
			res.NotFound = append(res.NotFound, s)
			continue
		}
		key := t.sid() + "\x00" + id.Folder
		g := byKey[key]
		if g == nil {
			g = &group{t: *t, folder: list[i], ids: map[uint32]string{}}
			byKey[key] = g
			out = append(out, g)
		}
		if _, dup := g.ids[id.UID]; !dup {
			g.ids[id.UID] = s
			g.uids = append(g.uids, id.UID)
		}
	}
	return out, nil
}

// settle records the uids of g that a change reached as done and the rest
// as not found.
func (g *group) settle(res *Result, reached []uint32) {
	for _, u := range g.uids {
		if slices.Contains(reached, u) {
			res.Done = append(res.Done, g.ids[u])
		} else {
			res.NotFound = append(res.NotFound, g.ids[u])
		}
	}
}

// FlagChange changes flags; nil leaves a flag as it is.
type FlagChange struct {
	Read           *bool
	Flagged        *bool
	Answered       *bool
	AddKeywords    []string
	RemoveKeywords []string
}

func (fc FlagChange) split() (add, remove []string, err error) {
	set := func(on *bool, flag string) {
		if on == nil {
			return
		}
		if *on {
			add = append(add, flag)
		} else {
			remove = append(remove, flag)
		}
	}
	set(fc.Read, storage.FlagSeen)
	set(fc.Flagged, storage.FlagFlagged)
	set(fc.Answered, storage.FlagAnswered)
	for _, k := range append(slices.Clone(fc.AddKeywords), fc.RemoveKeywords...) {
		if strings.HasPrefix(k, `\`) {
			return nil, nil, invalid("keywords cannot start with a backslash; use read, flagged and answered for those")
		}
	}
	add = append(add, fc.AddKeywords...)
	remove = append(remove, fc.RemoveKeywords...)
	if _, err := storage.NormalizeFlags(add); err != nil {
		return nil, nil, storeErr(err)
	}
	if _, err := storage.NormalizeFlags(remove); err != nil {
		return nil, nil, storeErr(err)
	}
	if len(add) == 0 && len(remove) == 0 {
		return nil, nil, invalid("say which flags to change")
	}
	return add, remove, nil
}

// SetFlags changes flags of messages. It needs write, except for the
// caller's own read state in a shared mailbox.
func (c *Client) SetFlags(ctx context.Context, ids []string, fc FlagChange) (Result, error) {
	add, remove, err := fc.split()
	if err != nil {
		return Result{}, err
	}
	onlySeen := fc.Flagged == nil && fc.Answered == nil && len(fc.AddKeywords) == 0 && len(fc.RemoveKeywords) == 0
	res := newResult()
	res.Flags = map[string][]string{}
	gs, err := c.groups(ctx, ids, &res)
	if err != nil {
		return Result{}, err
	}
	for _, g := range gs {
		if !(onlySeen && g.t.reader != "") {
			if err := g.t.need(writeRight); err != nil {
				return Result{}, err
			}
		}
	}
	st := c.b.Store()
	for _, g := range gs {
		var msgs []storage.Message
		if len(add) > 0 {
			if msgs, err = st.SetFlagsAs(ctx, g.t.sid(), g.folder.Name, g.uids, storage.FlagsAdd, add, g.t.reader); err != nil {
				return Result{}, storeErr(err)
			}
		}
		if len(remove) > 0 {
			if msgs, err = st.SetFlagsAs(ctx, g.t.sid(), g.folder.Name, g.uids, storage.FlagsRemove, remove, g.t.reader); err != nil {
				return Result{}, storeErr(err)
			}
		}
		var reached []uint32
		for _, m := range msgs {
			reached = append(reached, m.UID)
			res.Flags[g.ids[m.UID]] = m.Flags
		}
		g.settle(&res, reached)
	}
	return res, nil
}

// Move moves messages into a folder of a mailbox ("" for the own); Copy
// copies them. Within a mailbox or across, with the rights and quota of
// IMAP: moving needs write on both sides, copying write on the
// destination.
func (c *Client) Move(ctx context.Context, ids []string, mailbox, folder string) (Result, error) {
	return c.copyOrMove(ctx, ids, mailbox, folder, true)
}

// Copy copies messages, see Move.
func (c *Client) Copy(ctx context.Context, ids []string, mailbox, folder string) (Result, error) {
	return c.copyOrMove(ctx, ids, mailbox, folder, false)
}

func (c *Client) copyOrMove(ctx context.Context, ids []string, mailbox, folder string, move bool) (Result, error) {
	dst, _, err := c.resolve(mailbox)
	if err != nil {
		return Result{}, err
	}
	if err := dst.need(writeRight); err != nil {
		return Result{}, err
	}
	df, err := c.folder(ctx, dst.sid(), folder)
	if err != nil {
		return Result{}, storeErr(err)
	}
	res := newResult()
	res.Moved = map[string]string{}
	gs, err := c.groups(ctx, ids, &res)
	if err != nil {
		return Result{}, err
	}
	for _, g := range gs {
		if move {
			if err := g.t.need(writeRight); err != nil {
				return Result{}, err
			}
			if g.t.sid() == dst.sid() && g.folder.Name == df.Name {
				return Result{}, invalid("the messages are in that folder already")
			}
		}
	}
	if err := c.checkDisk(); err != nil {
		return Result{}, err
	}
	st := c.b.Store()
	for _, g := range gs {
		var cr storage.CopyResult
		switch {
		case g.t.sid() == dst.sid() && move:
			cr, err = st.Move(ctx, g.t.sid(), g.folder.Name, g.uids, df.Name)
		case g.t.sid() == dst.sid():
			cr, err = st.Copy(ctx, g.t.sid(), g.folder.Name, g.uids, df.Name)
		default:
			cr, err = st.CopyAcross(ctx, g.t.sid(), g.folder.Name, g.uids, dst.sid(), df.Name,
				storage.CrossOptions{Move: move, SrcReader: g.t.reader, DstReader: dst.reader})
		}
		if err != nil {
			return Result{}, storeErr(err)
		}
		g.settle(&res, cr.Source)
		for i, u := range cr.Source {
			res.Moved[g.ids[u]] = ID{Mailbox: dst.box.Address, Folder: df.Name, UIDValidity: cr.UIDValidity, UID: cr.Dest[i]}.String()
		}
	}
	return res, nil
}

// Delete moves messages to their mailbox's Trash, or deletes them for good
// when permanent is set or they are in Trash already. Needs write.
func (c *Client) Delete(ctx context.Context, ids []string, permanent bool) (Result, error) {
	res := newResult()
	res.Moved = map[string]string{}
	gs, err := c.groups(ctx, ids, &res)
	if err != nil {
		return Result{}, err
	}
	trash := map[string]storage.Folder{}
	for _, g := range gs {
		if err := g.t.need(writeRight); err != nil {
			return Result{}, err
		}
		if permanent || roleOf(g.folder) == RoleTrash {
			continue
		}
		if _, ok := trash[g.t.sid()]; ok {
			continue
		}
		f, err := c.folderByRole(ctx, g.t.sid(), RoleTrash)
		if err == ErrNotFound {
			return Result{}, invalid("the mailbox %s has no Trash folder; delete permanently instead", g.t.box.Address)
		} else if err != nil {
			return Result{}, err
		}
		trash[g.t.sid()] = f
	}
	st := c.b.Store()
	for _, g := range gs {
		if f, ok := trash[g.t.sid()]; ok && !permanent && roleOf(g.folder) != RoleTrash {
			if err := c.checkDisk(); err != nil {
				return Result{}, err
			}
			cr, err := st.Move(ctx, g.t.sid(), g.folder.Name, g.uids, f.Name)
			if err != nil {
				return Result{}, storeErr(err)
			}
			g.settle(&res, cr.Source)
			for i, u := range cr.Source {
				res.Moved[g.ids[u]] = ID{Mailbox: g.t.box.Address, Folder: f.Name, UIDValidity: cr.UIDValidity, UID: cr.Dest[i]}.String()
			}
			continue
		}
		removed, err := c.expunge(ctx, g)
		if err != nil {
			return Result{}, err
		}
		g.settle(&res, removed)
	}
	return res, nil
}

// expunge deletes the messages of g for good.
func (c *Client) expunge(ctx context.Context, g *group) ([]uint32, error) {
	st := c.b.Store()
	if _, err := st.SetFlagsAs(ctx, g.t.sid(), g.folder.Name, g.uids, storage.FlagsAdd, []string{storage.FlagDeleted}, g.t.reader); err != nil {
		return nil, storeErr(err)
	}
	removed, err := st.Expunge(ctx, g.t.sid(), g.folder.Name, g.uids)
	return removed, storeErr(err)
}
