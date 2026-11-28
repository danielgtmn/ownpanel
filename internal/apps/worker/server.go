package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// maxSpecBytes bounds the JSON of a Spec (its variables included).
const maxSpecBytes = 1 << 20

// Handler is the service's side of the socket (see apps.PathStatus for the
// endpoints). Whoever can open the socket may use it: the socket's folder
// lets in only the panel's user (ownpanel-apps.service).
func (w *Worker) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+apps.PathStatus, func(rw http.ResponseWriter, r *http.Request) {
		writeJSON(rw, w.Status())
	})
	mux.HandleFunc("GET "+apps.PathImages, func(rw http.ResponseWriter, r *http.Request) {
		imgs, err := w.Images(r.Context())
		if imgs == nil {
			imgs = []apps.Image{}
		}
		reply(rw, imgs, err)
	})
	mux.HandleFunc("GET "+apps.PathApps, func(rw http.ResponseWriter, r *http.Request) {
		writeJSON(rw, w.List())
	})
	one := apps.PathApps + "/{app}/{version}"
	mux.HandleFunc("PUT "+one, func(rw http.ResponseWriter, r *http.Request) {
		var spec apps.Spec
		dec := json.NewDecoder(http.MaxBytesReader(rw, r.Body, maxSpecBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&spec); err != nil {
			// The decoder's message may quote the request; it is not repeated.
			writeError(rw, errorf(statusBadRequest, "the request is not valid JSON of an app version"))
			return
		}
		in, err := w.RunVersion(r.Context(), r.PathValue("app"), r.PathValue("version"), spec)
		reply(rw, in, err)
	})
	mux.HandleFunc("GET "+one, func(rw http.ResponseWriter, r *http.Request) {
		in, err := w.Get(r.PathValue("app"), r.PathValue("version"))
		reply(rw, in, err)
	})
	mux.HandleFunc("POST "+one+"/stop", func(rw http.ResponseWriter, r *http.Request) {
		in, err := w.StopVersion(r.Context(), r.PathValue("app"), r.PathValue("version"))
		reply(rw, in, err)
	})
	mux.HandleFunc("POST "+one+"/start", func(rw http.ResponseWriter, r *http.Request) {
		in, err := w.StartVersion(r.Context(), r.PathValue("app"), r.PathValue("version"))
		reply(rw, in, err)
	})
	mux.HandleFunc("DELETE "+one, func(rw http.ResponseWriter, r *http.Request) {
		if err := w.RemoveVersion(r.Context(), r.PathValue("app"), r.PathValue("version")); err != nil {
			writeError(rw, err)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT "+one+"/image", w.handleImage)
	mux.HandleFunc("GET "+one+"/log", func(rw http.ResponseWriter, r *http.Request) {
		n := 0
		if v := r.URL.Query().Get("bytes"); v != "" {
			var err error
			if n, err = strconv.Atoi(v); err != nil || n < 0 {
				writeError(rw, errorf(statusBadRequest, "bytes must be a number"))
				return
			}
		}
		if _, err := w.Get(r.PathValue("app"), r.PathValue("version")); err != nil {
			writeError(rw, err)
			return
		}
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		if err := w.Log(r.PathValue("app"), r.PathValue("version"), n, rw); err != nil {
			w.log.Warn("reading an app's log", "app", r.PathValue("app"), "err", err)
		}
	})
	return mux
}

func reply(rw http.ResponseWriter, v any, err error) {
	if err != nil {
		writeError(rw, err)
		return
	}
	writeJSON(rw, v)
}

func writeJSON(rw http.ResponseWriter, v any) {
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(v)
}

// writeError answers with the message of an apiError; anything else is an
// internal error, logged, never sent: it may name the service's own paths.
func writeError(rw http.ResponseWriter, err error) {
	var ae *apiError
	if !errors.As(err, &ae) {
		ae = &apiError{http.StatusInternalServerError, "the app service failed; see its log"}
		slog.Default().Error("request failed", "err", err)
	}
	rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	rw.WriteHeader(ae.status)
	_, _ = io.WriteString(rw, ae.msg)
}

// Listen opens the socket at path, mode 0660: its folder decides who gets
// in. A stale socket of an earlier run is replaced; anything else there is
// an error.
func Listen(path string) (net.Listener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			return nil, fmt.Errorf("%s is in use: is the app service already running?", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Serve runs the service and answers on ln until ctx ends.
func Serve(ctx context.Context, w *Worker, ln net.Listener) error {
	srv := &http.Server{
		Handler:           w.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      3 * time.Minute,
		IdleTimeout:       time.Minute,
	}
	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shut); err != nil {
			srv.Close()
		}
	}()
	err := srv.Serve(ln)
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
