package api

import (
	"net/http"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Restoring a mailbox from a backup (#164); the panel checks who may.

func (s *Server) mailRestoreRoutes(mux *http.ServeMux) {
	mb := "/api/mail/domains/{domain}/mailboxes/{local_part}"
	mux.HandleFunc("GET "+mb+"/backups", s.listMailboxBackups)
	mux.HandleFunc("POST "+mb+"/restore", s.startMailRestore)
	mux.HandleFunc("GET "+mb+"/restore", s.getMailRestore)
	mux.HandleFunc("DELETE "+mb+"/restore", s.cancelMailRestore)
}

func (s *Server) listMailboxBackups(w http.ResponseWriter, r *http.Request) {
	id, ok := s.mailboxOfPath(w, r)
	if !ok {
		return
	}
	v, err := s.Panel.MailboxBackupList(r.Context(), actorOf(r), id)
	answer(w, http.StatusOK, v, err)
}

func (s *Server) startMailRestore(w http.ResponseWriter, r *http.Request) {
	id, ok := s.mailboxOfPath(w, r)
	if !ok {
		return
	}
	var body panel.MailRestoreInput
	if !decodeJSON(w, r, &body, `{"target": "<target id>", "snapshot": "20261128T030000Z-0123456789abcdef", "folder": "Restored 2026-11-28"}`) {
		return
	}
	v, err := s.Panel.RestoreMailbox(r.Context(), actorOf(r), id, body)
	answer(w, http.StatusAccepted, v, err)
}

// getMailRestore answers the restore under way or the last one, null if
// there was none since the panel started.
func (s *Server) getMailRestore(w http.ResponseWriter, r *http.Request) {
	id, ok := s.mailboxOfPath(w, r)
	if !ok {
		return
	}
	v, err := s.Panel.MailRestoreOf(r.Context(), actorOf(r), id)
	answer(w, http.StatusOK, v, err)
}

func (s *Server) cancelMailRestore(w http.ResponseWriter, r *http.Request) {
	id, ok := s.mailboxOfPath(w, r)
	if !ok {
		return
	}
	if err := s.Panel.CancelMailRestore(r.Context(), actorOf(r), id); err != nil {
		writeFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
