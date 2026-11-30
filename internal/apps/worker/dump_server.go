package worker

import (
	"bufio"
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
}
