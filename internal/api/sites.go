package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/caddy"
	"github.com/danielgtmn/ownpanel/internal/panel"
	"github.com/danielgtmn/ownpanel/internal/timeouts"
)

func (s *Server) siteRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sites", s.listSites)
	mux.HandleFunc("GET /api/sites/{name}", s.getSite)
	mux.HandleFunc("GET /api/sites/{name}/icon", s.siteIcon)
	mux.HandleFunc("PUT /api/sites/{name}", s.putSite)
	mux.HandleFunc("DELETE /api/sites/{name}", s.deleteSite)
	mux.HandleFunc("GET /api/sites/{name}/databases", s.siteDatabases)
	mux.HandleFunc("POST /api/sites/{name}/deployments", s.deploy)
	mux.HandleFunc("POST /api/sites/{name}/rollback", s.rollback)
	mux.HandleFunc("GET /api/sites/{name}/backup-versions", s.siteBackupVersions)
	mux.HandleFunc("POST /api/sites/{name}/backup-versions/restore", s.restoreSiteVersion)
	mux.HandleFunc("PUT /api/sites/{name}/backup", s.setSiteBackup)
	mux.HandleFunc("PUT /api/sites/{name}/kind", s.setSiteKind)
	mux.HandleFunc("GET "+panel.PreviewPermissionPath, s.previewCertificateAllowed)
	mux.HandleFunc("PUT /api/sites/{name}/app/settings", s.putSiteAppSettings)
	mux.HandleFunc("PUT /api/sites/{name}/app/variables", s.putSiteAppVariables)
	mux.HandleFunc("PUT /api/sites/{name}/image", s.putSiteImage)
	mux.HandleFunc("GET /api/apps/offered", s.appsOffered)
}

// appPreviewRoutes are reached without a session: the web server asks them
// before it passes a request to the preview of an app (caddy.Preview).
func (s *Server) appPreviewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+caddy.AppPreviewPath+"{label}", s.appPreview)
}

// appPreview answers the web server about a request to the preview of an
// app version: 204 lets it pass, anything else is what the visitor sees.
// The web server sends the preview's key itself; without the right one
// the answer is 404, as for a preview that does not exist.
func (s *Server) appPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !peerIsLoopback(r) {
		writeError(w, http.StatusNotFound, "no such API endpoint")
		return
	}
	ans, err := s.Panel.AppPreview(r.Context(), r.PathValue("label"), r.Header.Get(caddy.AppPreviewKeyHeader),
		r.Header.Get(caddy.AppPreviewUpstreamHeader))
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "Unknown preview.\n")
		return
	}
	if ans.Pass {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	h.Set("Retry-After", "3")
	w.WriteHeader(ans.Status)
	io.WriteString(w, ans.Page)
}

func (s *Server) putSiteAppSettings(w http.ResponseWriter, r *http.Request) {
	var body panel.AppSettingsInput
	if !decodeJSON(w, r, &body, `{"health_path": "/", "health_timeout_seconds": 60, "preset": "", "dockerfile": "", "port": 0}`) {
		return
	}
	site, err := s.Panel.SetSiteAppSettings(r.Context(), actorOf(r), r.PathValue("name"), body)
	answer(w, http.StatusOK, site, err)
}

// putSiteAppVariables replaces the variables of a running app; secret
// values are never in an answer.
func (s *Server) putSiteAppVariables(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Variables []panel.AppVariableInput `json:"variables"`
	}
	if !decodeJSON(w, r, &body, `{"variables": [{"name": "API_URL", "value": "https://api.example.com"}, {"name": "API_KEY", "value": "…", "secret": true}]}`) {
		return
	}
	site, err := s.Panel.SetSiteAppVariables(r.Context(), actorOf(r), r.PathValue("name"), body.Variables)
	answer(w, http.StatusOK, site, err)
}

// putSiteImage sets the ready-made image an app site runs and starts a
// build that fetches it; "" removes it (#238).
func (s *Server) putSiteImage(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Image *string `json:"image"`
	}
	if !decodeJSON(w, r, &body, `{"image": "ghcr.io/acme/app:1.2"}`) {
		return
	}
	if body.Image == nil {
		writeError(w, http.StatusBadRequest, `name the image, or "" to remove it: {"image": "ghcr.io/acme/app:1.2"}`)
		return
	}
	site, err := s.Panel.SetSiteImage(r.Context(), actorOf(r), r.PathValue("name"), *body.Image)
	answer(w, http.StatusOK, site, err)
}

func (s *Server) appsOffered(w http.ResponseWriter, r *http.Request) {
	ok, err := s.Panel.AppsOffered(r.Context(), actorOf(r))
	answer(w, http.StatusOK, struct {
		Offered bool `json:"offered"`
	}{ok}, err)
}

// setSiteBackup leaves a site's files out of backups, or takes them in
// again.
func (s *Server) setSiteBackup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Excluded *bool `json:"excluded"`
	}
	if !decodeJSON(w, r, &body, `{"excluded": true}`) {
		return
	}
	if body.Excluded == nil {
		writeError(w, http.StatusBadRequest, `say whether the site is left out of backups: {"excluded": true}`)
		return
	}
	v, err := s.Panel.SetSiteBackupExcluded(r.Context(), actorOf(r), r.PathValue("name"), *body.Excluded)
	answer(w, http.StatusOK, v, err)
}

// setSiteKind changes a site between files and app (#216).
func (s *Server) setSiteKind(w http.ResponseWriter, r *http.Request) {
	var body panel.SiteKindInput
	if !decodeJSON(w, r, &body, `{"kind": "app"} or {"kind": "static", "delete_data": true}`) {
		return
	}
	// Removing an app's data may take a while.
	timeouts.Extend(w)
	v, err := s.Panel.ChangeSiteKind(r.Context(), actorOf(r), r.PathValue("name"), body)
	answer(w, http.StatusOK, v, err)
}

// previewCertificateAllowed is asked by the web server before it obtains a
// certificate for a name below the preview domain: 200 for the address of a
// kept version, 404 for anything else. Only the web server on this machine
// may ask (it reaches the panel directly, not through a proxy), so the
// answers cannot be used from outside to find out which names exist.
func (s *Server) previewCertificateAllowed(w http.ResponseWriter, r *http.Request) {
	if !peerIsLoopback(r) || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Via") != "" {
		writeError(w, http.StatusNotFound, "no such API endpoint")
		return
	}
	ok, err := s.Panel.PreviewCertificateAllowed(r.Context(), r.URL.Query().Get("domain"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not a preview")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) listSites(w http.ResponseWriter, r *http.Request) {
	sites, err := s.Panel.Sites(r.Context(), actorOf(r))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sites)
}

func (s *Server) getSite(w http.ResponseWriter, r *http.Request) {
	site, err := s.Panel.Site(r.Context(), actorOf(r), r.PathValue("name"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, site)
}

func (s *Server) putSite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Domains []string `json:"domains"`
		// Kind "app" creates a site that runs as an app, with App as its
		// settings; "" or "static" a site of files.
		Kind string             `json:"kind"`
		App  *panel.AppSettings `json:"app"`
		// Image (kind "app") is a ready-made image the app runs (#238),
		// the same as app.image.
		Image string `json:"image"`
	}
	if !decodeJSON(w, r, &body, `{"domains": ["example.com"]}`) {
		return
	}
	var site panel.Site
	var err error
	switch body.Kind {
	case "", "static":
		if body.App != nil || body.Image != "" {
			writeError(w, http.StatusBadRequest, `app settings and images are only for "kind": "app"`)
			return
		}
		site, err = s.Panel.SaveSite(r.Context(), actorOf(r), r.PathValue("name"), body.Domains)
	case "app":
		var set panel.AppSettings
		if body.App != nil {
			set = *body.App
		}
		if body.Image != "" {
			if set.Image != "" && set.Image != body.Image {
				writeError(w, http.StatusBadRequest, "give the image once, as image")
				return
			}
			set.Image = body.Image
		}
		site, err = s.Panel.CreateAppSite(r.Context(), actorOf(r), r.PathValue("name"), body.Domains, set)
	default:
		writeError(w, http.StatusBadRequest, `kind must be "static" or "app"`)
		return
	}
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, site)
}

func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request) {
	// ?database=a&database=b deletes those databases with it (linked only
	// to it), which needs ?delete_data=true.
	q := r.URL.Query()
	in := panel.DeleteSiteInput{Databases: q["database"]}
	in.DeleteData, _ = strconv.ParseBool(q.Get("delete_data"))
	if len(in.Databases) > 0 {
		timeouts.Extend(w)
	}
	if err := s.Panel.DeleteSiteWith(r.Context(), actorOf(r), r.PathValue("name"), in); err != nil {
		writeFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) siteDatabases(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.SiteDatabases(r.Context(), actorOf(r), r.PathValue("name"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"databases": v})
}

// deploy publishes the raw archive in the body. ?live=false adds the new
// version without making it live.
func (s *Server) deploy(w http.ResponseWriter, r *http.Request) {
	timeouts.Extend(w) // large archives on slow links
	live := true
	switch v := r.URL.Query().Get("live"); v {
	case "", "true", "1":
	case "false", "0":
		live = false
	default:
		writeError(w, http.StatusBadRequest, "live must be true or false")
		return
	}
	p, err := s.Panel.PublishVersion(r.Context(), actorOf(r), r.PathValue("name"), http.MaxBytesReader(w, r.Body, MaxUploadBytes), live)
	writePublication(w, p, err)
}

// writePublication answers a publish. When only the web server could not be
// updated, the version exists: the answer carries it next to the error.
func writePublication(w http.ResponseWriter, p panel.Publication, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusCreated, p)
	case panel.KindOf(err) == panel.NotSynced:
		msg := err.Error()
		writeJSON(w, http.StatusBadGateway, struct {
			Error string `json:"error"`
			Code  string `json:"code"`
			panel.Publication
		}{strings.ToUpper(msg[:1]) + msg[1:], panel.CodeNotApplied, p})
	default:
		writeFailure(w, err)
	}
}

func (s *Server) rollback(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Release string `json:"release"`
	}
	// An empty body means "previous release".
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBytes)).Decode(&body)
	// An app's new version may take minutes to answer its health check.
	timeouts.Extend(w)
	site, err := s.Panel.MakeLive(r.Context(), actorOf(r), r.PathValue("name"), body.Release)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, site)
}

// siteIcon serves the icon found in the site's live release. The page shows
// it in an <img>, but an SVG opened directly must not run scripts either.
func (s *Server) siteIcon(w http.ResponseWriter, r *http.Request) {
	icon, err := s.Panel.SiteIcon(r.Context(), actorOf(r), r.PathValue("name"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	etag := `"` + url.PathEscape(icon.Release) + "/" + url.PathEscape(icon.Path) + `"`
	h := w.Header()
	h.Set("Content-Type", icon.ContentType)
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=300")
	h.Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match == etag || match == "W/"+etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(icon.Data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(icon.Data)
}

// siteBackupVersions lists the versions of a site that are in backups but
// no longer on the server.
func (s *Server) siteBackupVersions(w http.ResponseWriter, r *http.Request) {
	timeouts.Extend(w) // it looks through every backup on every target
	v, err := s.Panel.SiteBackupVersions(r.Context(), actorOf(r), r.PathValue("name"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// restoreSiteVersion adds a version from a backup as a new version that is
// not live; it answers like publishing one.
func (s *Server) restoreSiteVersion(w http.ResponseWriter, r *http.Request) {
	var body panel.RestoreSiteVersionInput
	if !decodeJSON(w, r, &body, `{"target": "…", "backup": "…", "version": "…"}`) {
		return
	}
	timeouts.Extend(w) // a large version comes over the network
	p, err := s.Panel.RestoreSiteVersion(r.Context(), actorOf(r), r.PathValue("name"), body)
	writePublication(w, p, err)
}
