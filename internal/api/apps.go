package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// appRoutes: the status, the log, restarting and stopping of a site's app,
// and the administrators' overview of every app. A site that does not run
// as an app answers 404 like a missing one.
func (s *Server) appRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/apps", s.listApps)
	mux.HandleFunc("GET /api/sites/{name}/app", s.getSiteApp)
	mux.HandleFunc("GET /api/sites/{name}/app/log", s.getSiteAppLog)
	mux.HandleFunc("GET /api/sites/{name}/app/log/live", s.followSiteAppLog)
	mux.HandleFunc("POST /api/sites/{name}/app/restart", s.restartSiteApp)
	mux.HandleFunc("POST /api/sites/{name}/app/stop", s.stopSiteApp)
}

// appLogHeartbeat keeps a live log open through proxies while the app
// prints nothing.
var appLogHeartbeat = 20 * time.Second

func (s *Server) listApps(w http.ResponseWriter, r *http.Request) {
	list, err := s.Panel.AppsOverview(r.Context(), actorOf(r))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) getSiteApp(w http.ResponseWriter, r *http.Request) {
	app, err := s.Panel.SiteApp(r.Context(), actorOf(r), r.PathValue("name"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, app)
}

// logBytes reads ?bytes=; 0 means the default.
func logBytes(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("bytes")
	if v == "" {
		return 0, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("bytes must be a number from 0 to %d", panel.MaxAppLogBytes))
		return 0, false
	}
	return n, true
}

func (s *Server) getSiteAppLog(w http.ResponseWriter, r *http.Request) {
	n, ok := logBytes(w, r)
	if !ok {
		return
	}
	log, err := s.Panel.SiteAppLog(r.Context(), actorOf(r), r.PathValue("name"), r.URL.Query().Get("version"), n)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, log)
}

// followSiteAppLog streams a version's log as server-sent events: first
// "version" with the version followed, then one "line" event per line
// (JSON of panel.AppLogLine: the end of the log, then new lines as they
// come), comments as a heartbeat, and "end" when the stream ends (the
// version was removed, the time of a live log ran out, or the app service
// went away). Errors before the first event are JSON like everywhere else.
func (s *Server) followSiteAppLog(w http.ResponseWriter, r *http.Request) {
	n, ok := logBytes(w, r)
	if !ok {
		return
	}
	rc := http.NewResponseController(w)
	var mu sync.Mutex
	started := false
	send := func(event, data string) error {
		mu.Lock()
		defer mu.Unlock()
		if _, err := io.WriteString(w, "event: "+event+"\ndata: "+data+"\n\n"); err != nil {
			return err
		}
		return rc.Flush()
	}
	stop := make(chan struct{})
	var beats sync.WaitGroup
	defer func() {
		close(stop)
		beats.Wait()
	}()
	err := s.Panel.FollowSiteAppLog(r.Context(), actorOf(r), r.PathValue("name"), r.URL.Query().Get("version"), n,
		func(version string) {
			_ = rc.SetWriteDeadline(time.Now().Add(panel.AppLogStreamTime + time.Minute))
			h := w.Header()
			h.Set("Content-Type", "text/event-stream; charset=utf-8")
			h.Set("Cache-Control", "no-store")
			h.Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
			started = true
			name, _ := json.Marshal(version)
			_ = send("version", string(name))
			beats.Add(1)
			go func() {
				defer beats.Done()
				tick := time.NewTicker(appLogHeartbeat)
				defer tick.Stop()
				for {
					select {
					case <-stop:
						return
					case <-tick.C:
					}
					mu.Lock()
					_, _ = io.WriteString(w, ": still here\n\n")
					_ = rc.Flush()
					mu.Unlock()
				}
			}()
		},
		func(line panel.AppLogLine) error {
			data, err := json.Marshal(line)
			if err != nil {
				return err
			}
			return send("line", string(data))
		})
	if !started {
		if err == nil {
			err = errors.New("the log could not be opened")
		}
		writeFailure(w, err)
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	data, _ := json.Marshal(msg)
	_ = send("end", string(data))
}

// appVersionBody reads {"version": "…"}; an empty body means the live
// version.
func appVersionBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Version string `json:"version"`
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSONBytes))
	if err == nil && len(data) > 0 {
		err = json.Unmarshal(data, &body)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, `request body must be empty or JSON like {"version": "20261128T120000Z-abc123"}`)
		return "", false
	}
	return body.Version, true
}

func (s *Server) restartSiteApp(w http.ResponseWriter, r *http.Request) {
	version, ok := appVersionBody(w, r)
	if !ok {
		return
	}
	v, err := s.Panel.RestartApp(r.Context(), actorOf(r), r.PathValue("name"), version)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) stopSiteApp(w http.ResponseWriter, r *http.Request) {
	version, ok := appVersionBody(w, r)
	if !ok {
		return
	}
	v, err := s.Panel.StopApp(r.Context(), actorOf(r), r.PathValue("name"), version)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
