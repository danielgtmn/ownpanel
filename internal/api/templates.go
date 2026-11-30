package api

import (
	"net/http"
	"strconv"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// App templates (#243).
func (s *Server) templateRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/templates", s.listTemplates)
	mux.HandleFunc("GET /api/templates/{id}", s.getTemplate)
	mux.HandleFunc("GET /api/templates/{id}/icon.svg", s.templateIcon)
	mux.HandleFunc("POST /api/templates/{id}/install", s.installTemplate)
	// How far an install got, also once its site is gone (#260).
	mux.HandleFunc("GET /api/sites/{name}/install", s.templateInstall)
}

func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.Templates(r.Context(), actorOf(r))
	answer(w, http.StatusOK, v, err)
}

func (s *Server) getTemplate(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.Template(r.Context(), actorOf(r), r.PathValue("id"))
	answer(w, http.StatusOK, v, err)
}

// templateIcon serves a template's icon as an image that can run and load
// nothing, like a site's icon.
func (s *Server) templateIcon(w http.ResponseWriter, r *http.Request) {
	icon, err := s.Panel.TemplateIcon(r.Context(), actorOf(r), r.PathValue("id"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/svg+xml")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	h.Set("X-Content-Type-Options", "nosniff")
	// The icons are part of the binary: they change with an update only.
	h.Set("Cache-Control", "private, max-age=3600")
	h.Set("Content-Length", strconv.Itoa(len(icon)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(icon)
}

func (s *Server) installTemplate(w http.ResponseWriter, r *http.Request) {
	var body panel.InstallRequest
	if !decodeJSON(w, r, &body, `{"site": "analytics", "domain": "analytics.example.com", "inputs": {}}`) {
		return
	}
	// It answers once the site and its databases exist; the rest goes on
	// (GET /api/sites/{name}/install).
	v, err := s.Panel.InstallTemplate(r.Context(), actorOf(r), r.PathValue("id"), body)
	answer(w, http.StatusCreated, v, err)
}

func (s *Server) templateInstall(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.TemplateInstallOf(r.Context(), actorOf(r), r.PathValue("name"))
	answer(w, http.StatusOK, v, err)
}
