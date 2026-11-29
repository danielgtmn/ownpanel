package api

import (
	"net/http"

	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/timeouts"
)

// The data of app sites (#147).
func (s *Server) appDataRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sites/{name}/app/data", s.getAppData)
	mux.HandleFunc("PUT /api/sites/{name}/app/data", s.putAppData)
	mux.HandleFunc("GET /api/sites/{name}/app/data/backups", s.appDataBackups)
	mux.HandleFunc("POST /api/sites/{name}/app/data/restore", s.restoreAppData)
}

func (s *Server) getAppData(w http.ResponseWriter, r *http.Request) {
	d, err := s.Panel.SiteAppData(r.Context(), actorOf(r), r.PathValue("name"))
	answer(w, http.StatusOK, d, err)
}

func (s *Server) putAppData(w http.ResponseWriter, r *http.Request) {
	var body struct {
		LimitBytes int64 `json:"limit_bytes"`
	}
	if !decodeJSON(w, r, &body, `{"limit_bytes": 1073741824}`) {
		return
	}
	d, err := s.Panel.SetSiteAppDataLimit(r.Context(), actorOf(r), r.PathValue("name"), body.LimitBytes)
	answer(w, http.StatusOK, d, err)
}

func (s *Server) appDataBackups(w http.ResponseWriter, r *http.Request) {
	timeouts.Extend(w) // it looks through every backup on every target
	v, err := s.Panel.SiteAppDataBackups(r.Context(), actorOf(r), r.PathValue("name"))
	answer(w, http.StatusOK, v, err)
}

func (s *Server) restoreAppData(w http.ResponseWriter, r *http.Request) {
	var body panel.RestoreAppDataInput
	if !decodeJSON(w, r, &body, `{"target": "…", "backup": "…"}`) {
		return
	}
	timeouts.Extend(w) // the data comes over the network
	d, err := s.Panel.RestoreSiteAppData(r.Context(), actorOf(r), r.PathValue("name"), body)
	answer(w, http.StatusOK, d, err)
}
