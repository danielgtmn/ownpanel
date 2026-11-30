package api

import (
	"net/http"
	"strconv"

	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/timeouts"
)

// Databases (#241). Answers that show the password (creating one,
// resetting it) are never cached, like every JSON answer.
func (s *Server) databaseRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/databases", s.listDatabases)
	mux.HandleFunc("POST /api/databases", s.createDatabase)
	mux.HandleFunc("GET /api/databases/{name}", s.getDatabase)
	mux.HandleFunc("DELETE /api/databases/{name}", s.deleteDatabase)
	mux.HandleFunc("POST /api/databases/{name}/links", s.linkDatabase)
	mux.HandleFunc("DELETE /api/databases/{name}/links/{site}", s.unlinkDatabase)
	mux.HandleFunc("PUT /api/databases/{name}/limits", s.setDatabaseLimits)
	mux.HandleFunc("POST /api/databases/{name}/password", s.resetDatabasePassword)
	mux.HandleFunc("GET /api/databases/{name}/backups", s.databaseBackups)
	mux.HandleFunc("POST /api/databases/{name}/restore", s.restoreDatabase)
	mux.HandleFunc("PUT /api/databases/{name}/public", s.exposeDatabase)
	mux.HandleFunc("GET /api/databases/{name}/ca.pem", s.databaseCA)
}

func (s *Server) listDatabases(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.Databases(r.Context(), actorOf(r))
	answer(w, http.StatusOK, v, err)
}

func (s *Server) createDatabase(w http.ResponseWriter, r *http.Request) {
	var body panel.DatabaseInput
	if !decodeJSON(w, r, &body, `{"name": "shop-db", "engine": "postgres", "major": "17"}`) {
		return
	}
	v, err := s.Panel.CreateDatabase(r.Context(), actorOf(r), body)
	answer(w, http.StatusCreated, v, err)
}

func (s *Server) getDatabase(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.Database(r.Context(), actorOf(r), r.PathValue("name"))
	answer(w, http.StatusOK, v, err)
}

func (s *Server) deleteDatabase(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	yes := func(k string) bool { b, _ := strconv.ParseBool(q.Get(k)); return b }
	timeouts.Extend(w) // linked apps start again without it
	err := s.Panel.DeleteDatabase(r.Context(), actorOf(r), r.PathValue("name"),
		panel.DeleteDatabaseInput{DeleteData: yes("delete_data"), Unlink: yes("unlink"), StopApps: yes("stop_apps")})
	if err != nil {
		answer(w, 0, nil, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) linkDatabase(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Site string            `json:"site"`
		Vars map[string]string `json:"vars"`
		// Replace moves the site's link from this database to the new one.
		Replace string `json:"replace"`
	}
	if !decodeJSON(w, r, &body, `{"site": "shop", "vars": {"DATABASE_URL": "url"}}`) {
		return
	}
	timeouts.Extend(w) // the app starts again with the link
	var v panel.Database
	var err error
	if body.Replace != "" {
		v, err = s.Panel.SwitchDatabase(r.Context(), actorOf(r), r.PathValue("name"), body.Site, body.Replace, body.Vars)
	} else {
		v, err = s.Panel.LinkDatabase(r.Context(), actorOf(r), r.PathValue("name"), body.Site, body.Vars)
	}
	answer(w, http.StatusOK, v, err)
}

func (s *Server) unlinkDatabase(w http.ResponseWriter, r *http.Request) {
	timeouts.Extend(w)
	stop, _ := strconv.ParseBool(r.URL.Query().Get("stop_app"))
	v, err := s.Panel.UnlinkDatabase(r.Context(), actorOf(r), r.PathValue("name"), r.PathValue("site"), panel.UnlinkInput{StopApp: stop})
	answer(w, http.StatusOK, v, err)
}

func (s *Server) setDatabaseLimits(w http.ResponseWriter, r *http.Request) {
	var body panel.DatabaseLimitsInput
	if !decodeJSON(w, r, &body, `{"memory_mb": 512, "data_mb": 2048}`) {
		return
	}
	timeouts.Extend(w)
	v, err := s.Panel.SetDatabaseLimits(r.Context(), actorOf(r), r.PathValue("name"), body)
	answer(w, http.StatusOK, v, err)
}

func (s *Server) resetDatabasePassword(w http.ResponseWriter, r *http.Request) {
	timeouts.Extend(w) // the database and its apps start again
	v, err := s.Panel.ResetDatabasePassword(r.Context(), actorOf(r), r.PathValue("name"))
	answer(w, http.StatusOK, v, err)
}

func (s *Server) databaseBackups(w http.ResponseWriter, r *http.Request) {
	timeouts.Extend(w) // it looks through every backup on every target
	v, err := s.Panel.DatabaseBackupList(r.Context(), actorOf(r), r.PathValue("name"))
	answer(w, http.StatusOK, v, err)
}

func (s *Server) restoreDatabase(w http.ResponseWriter, r *http.Request) {
	var body panel.RestoreDatabaseInput
	if !decodeJSON(w, r, &body, `{"target": "…", "backup": "…"}`) {
		return
	}
	timeouts.Extend(w)
	v, err := s.Panel.RestoreDatabase(r.Context(), actorOf(r), r.PathValue("name"), body)
	answer(w, http.StatusOK, v, err)
}

func (s *Server) exposeDatabase(w http.ResponseWriter, r *http.Request) {
	var body panel.ExposeRequest
	if !decodeJSON(w, r, &body, `{"enabled": true, "allow": ["203.0.113.0/24"]}`) {
		return
	}
	timeouts.Extend(w) // the database (and for MongoDB its apps) start again
	v, err := s.Panel.ExposeDatabase(r.Context(), actorOf(r), r.PathValue("name"), body)
	answer(w, http.StatusOK, v, err)
}

// databaseCA serves the certificate of the authority that signs the
// certificates of exposed databases, as a file to keep (public data).
func (s *Server) databaseCA(w http.ResponseWriter, r *http.Request) {
	pem, err := s.Panel.DatabaseCA(r.Context(), actorOf(r), r.PathValue("name"))
	if err != nil {
		answer(w, 0, nil, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="`+panel.DatabaseCAFile+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(pem))
}
