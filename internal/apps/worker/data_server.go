package worker

import (
	"bufio"
	"encoding/json"
	"net/http"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// dataRoutes are the socket endpoints of the apps' data (apps.PathData).
func (w *Worker) dataRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+apps.PathData, func(rw http.ResponseWriter, r *http.Request) {
		list := w.DataList()
		if list == nil {
			list = []apps.Data{}
		}
		writeJSON(rw, list)
	})
	one := apps.PathData + "/{app}"
	mux.HandleFunc("GET "+one, func(rw http.ResponseWriter, r *http.Request) {
		d, err := w.DataOf(r.PathValue("app"))
		reply(rw, d, err)
	})
	mux.HandleFunc("PUT "+one+"/limit", func(rw http.ResponseWriter, r *http.Request) {
		var in apps.DataLimit
		dec := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			writeError(rw, errorf(statusBadRequest, "the request is not valid JSON of a limit"))
			return
		}
		d, err := w.SetDataLimit(r.Context(), r.PathValue("app"), in.LimitBytes)
		reply(rw, d, err)
	})
	mux.HandleFunc("DELETE "+one, func(rw http.ResponseWriter, r *http.Request) {
		if err := w.RemoveData(r.Context(), r.PathValue("app")); err != nil {
			writeError(rw, err)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET "+one+"/archive", func(rw http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(rw)
		_ = rc.SetWriteDeadline(time.Now().Add(apps.DataStreamTimeout))
		app := r.PathValue("app")
		// Errors before the first byte are answered; later the
		// connection is cut, so the stream never looks complete.
		sw := &startWriter{rw: rw}
		bw := bufio.NewWriterSize(sw, 256<<10)
		err := w.PackData(r.Context(), app, bw)
		if err == nil {
			err = bw.Flush()
		}
		if err != nil {
			if !sw.started {
				writeError(rw, err)
				return
			}
			w.log.Warn("sending the data of an app broke off", "app", app, "err", err)
			panic(http.ErrAbortHandler)
		}
	})
	mux.HandleFunc("PUT "+one+"/archive", func(rw http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(rw)
		_ = rc.SetReadDeadline(time.Now().Add(apps.DataStreamTimeout))
		_ = rc.SetWriteDeadline(time.Now().Add(apps.DataStreamTimeout))
		d, err := w.RestoreData(r.Context(), r.PathValue("app"), r.Body)
		reply(rw, d, err)
	})
}

// startWriter sends the status line with the first byte.
type startWriter struct {
	rw          http.ResponseWriter
	started     bool
	contentType string // default application/x-tar
}

func (s *startWriter) Write(b []byte) (int, error) {
	if !s.started {
		s.started = true
		ct := s.contentType
		if ct == "" {
			ct = "application/x-tar"
		}
		s.rw.Header().Set("Content-Type", ct)
		s.rw.WriteHeader(http.StatusOK)
	}
	return s.rw.Write(b)
}
