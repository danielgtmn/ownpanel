package worker

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// dumpRoutes are the dump and restore of a database (apps.DumpVersion).
// They are more specific than /apps/{app}/{version}, so they win.
func (w *Worker) dumpRoutes(mux *http.ServeMux) {
	path := apps.PathApps + "/{app}/" + apps.DumpVersion
	mux.HandleFunc("GET "+path, func(rw http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(rw)
		_ = rc.SetWriteDeadline(time.Now().Add(apps.DataStreamTimeout))
		app := r.PathValue("app")
		// Errors before the first byte are answered; later the
		// connection is cut, so the dump never looks complete.
		sw := &startWriter{rw: rw, contentType: "application/octet-stream"}
		bw := bufio.NewWriterSize(sw, 256<<10)
		err := w.Dump(r.Context(), app, bw)
		if err == nil {
			err = bw.Flush()
		}
		if err != nil {
			if !sw.started {
				writeError(rw, err)
				return
			}
			w.log.Warn("sending the dump of a database broke off", "app", app, "err", err)
			panic(http.ErrAbortHandler)
		}
		if !sw.started {
			sw.rw.Header().Set("Content-Type", "application/octet-stream")
			sw.rw.WriteHeader(http.StatusOK)
		}
	})
	mux.HandleFunc("PUT "+path, func(rw http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(rw)
		_ = rc.SetReadDeadline(time.Now().Add(apps.DataStreamTimeout))
		_ = rc.SetWriteDeadline(time.Now().Add(apps.DataStreamTimeout))
		if err := w.Restore(r.Context(), r.PathValue("app"), r.Body); err != nil {
			writeError(rw, err)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT "+apps.PathDatabases+"/{app}/password", func(rw http.ResponseWriter, r *http.Request) {
		var in apps.PasswordInput
		dec := json.NewDecoder(io.LimitReader(r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			writeError(rw, errorf(statusBadRequest, "the request is not valid"))
			return
		}
		err := w.SetPassword(r.Context(), r.PathValue("app"), in.Password)
		if err != nil {
			writeError(rw, err)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	})
}
