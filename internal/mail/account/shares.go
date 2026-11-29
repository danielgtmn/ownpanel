package account

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/mail/dav"
	"github.com/danielgtmn/ownpanel/internal/mail/davobj"
	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// Sharing calendars and address books with mailboxes of the same
// organisation (G4b). Shares are the person's own data in mail.db: the
// panel neither stores nor changes them. Whether a share is in effect is
// checked again on every calendar or contacts request; here, shares that
// no longer fit are shown as not in effect.

// shareView is one mailbox a collection is shared with.
type shareView struct {
	// Address is "" when the mailbox no longer exists.
	Address     string `json:"address"`
	DisplayName string `json:"display_name"`
	Access      string `json:"access"`
	// Active is false when the share is not in effect (another
	// organisation, a shared or removed mailbox).
	Active bool `json:"active"`
}

func (h *Handler) shareViews(dir *directory.Directory, owner string, shares []storage.DAVShare) []shareView {
	out := []shareView{}
	for _, sh := range shares {
		v := shareView{Access: sh.Access, Active: dir.MayShareCollection(owner, sh.Receiver)}
		if m, ok := dir.MailboxByStorageID(sh.Receiver); ok {
			v.Address, v.DisplayName = m.Address, m.DisplayName
		}
		out = append(out, v)
	}
	return out
}

func (h *Handler) collectionShares(w http.ResponseWriter, r *http.Request, s *session) {
	c, ok := h.collectionOf(w, r, s)
	if !ok {
		return
	}
	h.writeShares(w, r, s, c)
}

func (h *Handler) writeShares(w http.ResponseWriter, r *http.Request, s *session, c storage.DAVCollection) {
	list, err := h.opts.Backend.Store().DAVShares(r.Context(), s.mailbox.StorageID, c.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Shares []shareView `json:"shares"`
	}{h.shareViews(h.opts.Backend.Directory(), s.mailbox.StorageID, list)})
}

func (h *Handler) setCollectionShares(w http.ResponseWriter, r *http.Request, s *session) {
	var in struct {
		Shares []struct {
			Address string `json:"address"`
			Access  string `json:"access"`
		} `json:"shares"`
	}
	if !decode(w, r, &in) {
		return
	}
	c, ok := h.collectionOf(w, r, s)
	if !ok {
		return
	}
	what := "calendar"
	if c.Kind != davobj.Calendar {
		what = "address book"
	}
	if len(in.Shares) > storage.MaxDAVSharesPerCollection {
		writeError(w, http.StatusBadRequest, "A "+what+" can be shared with at most "+strconv.Itoa(storage.MaxDAVSharesPerCollection)+" people.")
		return
	}
	st := h.opts.Backend.Store()
	have, err := st.DAVShares(r.Context(), s.mailbox.StorageID, c.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	dir := h.opts.Backend.Directory()
	ownOrg, _ := dir.OrganisationOf(s.mailbox.StorageID)
	noMailbox := func(addr string) {
		writeError(w, http.StatusBadRequest, "There is no mailbox "+addr+" in your organisation.")
	}
	specs := []storage.DAVShareSpec{}
	for _, x := range in.Shares {
		addr := directory.Normalize(x.Address)
		if addr == s.mailbox.Address {
			writeError(w, http.StatusBadRequest, "You can't share a "+what+" with yourself.")
			return
		}
		other, ok := dir.Mailbox(addr)
		var org string
		if ok {
			org, _ = dir.OrganisationOf(other.StorageID)
		}
		// Shares made before stay listable while they are not in
		// effect (SetDAVShares decides that again in its transaction);
		// anything else must be a person of the organisation. Mailboxes
		// outside it all get the same answer, so nothing about them shows.
		kept := ok && slices.ContainsFunc(have, func(sh storage.DAVShare) bool { return sh.Receiver == other.StorageID })
		switch {
		case !ok:
			noMailbox(addr)
			return
		case !kept && org != ownOrg:
			noMailbox(addr)
			return
		case !kept && other.NoSignIn():
			writeError(w, http.StatusBadRequest, addr+" is a shared mailbox; share with the people who use it instead.")
			return
		case !kept && !dir.MayShareCollection(s.mailbox.StorageID, other.StorageID):
			noMailbox(addr)
			return
		case !storage.ValidShareAccess(x.Access):
			writeError(w, http.StatusBadRequest, "Choose what "+addr+" may do.")
			return
		case slices.ContainsFunc(specs, func(sp storage.DAVShareSpec) bool { return sp.Receiver == other.StorageID }):
			writeError(w, http.StatusBadRequest, addr+" is listed twice.")
			return
		}
		specs = append(specs, storage.DAVShareSpec{Receiver: other.StorageID, Access: x.Access})
	}
	err = st.SetDAVShares(r.Context(), s.mailbox.StorageID, c.ID, specs, dir.MayShareCollection)
	var tooMany *storage.TooManyReceivedError
	var mayNot *storage.MayNotReceiveError
	switch {
	case errors.As(err, &mayNot):
		// The list changed meanwhile (removed by someone else) and the
		// mailbox can no longer receive.
		addr := mayNot.Receiver
		if m, ok := dir.MailboxByStorageID(mayNot.Receiver); ok {
			addr = m.Address
		}
		noMailbox(addr)
		return
	case errors.As(err, &tooMany):
		addr := tooMany.Receiver
		if m, ok := dir.MailboxByStorageID(tooMany.Receiver); ok {
			addr = m.Address
		}
		writeError(w, http.StatusConflict, addr+" already has as many shared calendars and address books as there can be ("+strconv.Itoa(storage.MaxDAVSharesReceived)+").")
		return
	case errors.Is(err, storage.ErrNoCollection):
		writeError(w, http.StatusNotFound, "That calendar or address book doesn't exist (anymore).")
		return
	case err != nil:
		h.fail(w, err)
		return
	}
	h.writeShares(w, r, s, c)
}

// receivedView is a calendar or address book shared with the mailbox.
type receivedView struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// DisplayName is the name programs show, Name the owner's one.
	DisplayName      string `json:"display_name"`
	Name             string `json:"name"`
	Color            string `json:"color"`
	OwnerAddress     string `json:"owner_address"`
	OwnerDisplayName string `json:"owner_display_name"`
	Access           string `json:"access"`
}

func (h *Handler) receivedCollections(w http.ResponseWriter, r *http.Request, s *session) {
	list, err := h.opts.Backend.Store().ReceivedDAVShares(r.Context(), s.mailbox.StorageID)
	if err != nil {
		h.fail(w, err)
		return
	}
	dir := h.opts.Backend.Directory()
	out := struct {
		Received []receivedView `json:"received"`
	}{Received: []receivedView{}}
	for _, sh := range list {
		// Shares not in effect are not shown to the receiver.
		if !dir.MayShareCollection(sh.Owner, s.mailbox.StorageID) {
			continue
		}
		owner, _ := dir.MailboxByStorageID(sh.Owner)
		share := sh.DAVShare
		v := dav.View{Owner: owner, Coll: sh.Collection, Share: &share}
		name := sh.Collection.DisplayName
		if name == "" {
			name = sh.Collection.Name
		}
		out.Received = append(out.Received, receivedView{ID: sh.ID, Kind: sh.Collection.Kind, DisplayName: v.DisplayName(), Name: name,
			Color: v.Color(), OwnerAddress: owner.Address, OwnerDisplayName: owner.DisplayName, Access: sh.Access})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) removeReceived(w http.ResponseWriter, r *http.Request, s *session) {
	err := h.opts.Backend.Store().DeleteReceivedDAVShare(r.Context(), s.mailbox.StorageID, r.PathValue("id"))
	if errors.Is(err, storage.ErrNoShare) {
		writeError(w, http.StatusNotFound, "That calendar or address book isn't shared with you (anymore).")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// sharePeople lists the mailboxes a calendar or address book may be
// shared with, for suggestions: the personal mailboxes of the person's
// organisation (what the directory address book shows anyway).
func (h *Handler) sharePeople(w http.ResponseWriter, r *http.Request, s *session) {
	dir := h.opts.Backend.Directory()
	type person struct {
		Address     string `json:"address"`
		DisplayName string `json:"display_name"`
	}
	out := struct {
		People []person `json:"people"`
	}{People: []person{}}
	for _, m := range dir.Config().Mailboxes {
		if dir.MayShareCollection(s.mailbox.StorageID, m.StorageID) {
			out.People = append(out.People, person{Address: m.Address, DisplayName: m.DisplayName})
		}
	}
	slices.SortFunc(out.People, func(a, b person) int { return strings.Compare(a.Address, b.Address) })
	writeJSON(w, http.StatusOK, out)
}

// sharesByCollection groups a mailbox's shares by collection id.
func sharesByCollection(list []storage.DAVShare) map[string][]storage.DAVShare {
	out := map[string][]storage.DAVShare{}
	for _, sh := range list {
		out[sh.CollectionID] = append(out[sh.CollectionID], sh)
	}
	return out
}
