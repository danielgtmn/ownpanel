package account

import (
	"errors"
	"net/http"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/oauth"
)

// Connecting AI programs by address (G7b): the consent page reads the
// request (no session needed: it shows what is asking before the person
// signs in) and answers it with the mailbox's session; the account page
// lists and removes connected programs.

type programView struct {
	Name         string `json:"name"`
	SelfReported bool   `json:"self_reported"`
	Host         string `json:"host"`
	RedirectHost string `json:"redirect_host"`
}

func (h *Handler) connectRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /account/api/connect/{request}", h.connectRequest)
	mux.HandleFunc("POST /account/api/connect/{request}", h.authed(h.connectDecide))
	mux.HandleFunc("GET /account/api/connected-programs", h.authed(h.connectedPrograms))
	mux.HandleFunc("DELETE /account/api/connected-programs/{id}", h.authed(h.disconnectProgram))
}

func (h *Handler) connectRequest(w http.ResponseWriter, r *http.Request) {
	if h.opts.OAuth == nil {
		writeError(w, http.StatusNotFound, oauth.ErrRequestGone.Error())
		return
	}
	v, ok := h.opts.OAuth.Request(r.PathValue("request"))
	if !ok {
		writeError(w, http.StatusNotFound, oauth.ErrRequestGone.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"program":    programView{Name: v.Name, SelfReported: v.SelfReported, Host: v.Host, RedirectHost: v.RedirectHost},
		"expires_at": v.Expires.UTC(),
	})
}

func (h *Handler) connectDecide(w http.ResponseWriter, r *http.Request, s *session) {
	var in struct {
		Accept bool     `json:"accept"`
		Rights []string `json:"rights"`
	}
	if !decode(w, r, &in) {
		return
	}
	rights, ok := oauth.ParseRights(in.Rights)
	if !ok {
		writeError(w, http.StatusBadRequest, "Choose what the program may do.")
		return
	}
	if h.opts.OAuth == nil {
		writeError(w, http.StatusNotFound, oauth.ErrRequestGone.Error())
		return
	}
	to, err := h.opts.OAuth.Decide(r.Context(), r.PathValue("request"), &s.mailbox, in.Accept, rights)
	switch {
	case errors.Is(err, oauth.ErrRequestGone):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, oauth.ErrNotAllowed):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, oauth.ErrTooMany):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		h.fail(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"redirect_to": to})
	}
}

type connectedView struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	SelfReported bool       `json:"self_reported"`
	Host         string     `json:"host"`
	Rights       []string   `json:"rights"`
	CreatedAt    time.Time  `json:"created_at"`
	LastUsedAt   *time.Time `json:"last_used_at"`
}

func (h *Handler) connectedPrograms(w http.ResponseWriter, r *http.Request, s *session) {
	out := []connectedView{}
	if h.opts.OAuth != nil {
		list, err := h.opts.OAuth.Connections(r.Context(), s.mailbox.StorageID)
		if err != nil {
			h.fail(w, err)
			return
		}
		for _, c := range list {
			v := connectedView{ID: c.ID, Name: c.Name, SelfReported: c.SelfReported, Host: c.Host, Rights: c.Rights.Names(),
				CreatedAt: c.Created.UTC()}
			if !c.LastUsed.IsZero() {
				t := c.LastUsed.UTC()
				v.LastUsedAt = &t
			}
			out = append(out, v)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"programs": out})
}

func (h *Handler) disconnectProgram(w http.ResponseWriter, r *http.Request, s *session) {
	ok := false
	if h.opts.OAuth != nil {
		var err error
		if ok, err = h.opts.OAuth.Disconnect(r.Context(), &s.mailbox, r.PathValue("id")); err != nil {
			h.fail(w, err)
			return
		}
	}
	if !ok {
		writeError(w, http.StatusNotFound, "This program is not connected (any more).")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
