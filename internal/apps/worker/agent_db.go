package worker

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// The agent's part of databases (#239).
//
// POST /socket?app=A&owner=N gives the new socket folder sockets/A.new
// (made by the app service) to the id N of the app user's namespace.
//
// POST /exec?name=C&engine=E&op=O runs the fixed command O (ExecReady,
// ExecDump, ExecRestore, ExecPassword) of engine E in the running container C, as the
// engine's user: the body is its standard input, the answer its standard
// output, and the trailers say how it ended. Its standard error is only
// counted, never passed on or logged: it may quote the database's data.

const (
	trailerExit   = "Ownpanel-Exit"
	trailerErrors = "Ownpanel-Errors"
)

// execTimeout bounds a command of an engine: readiness is quick, a dump or
// restore may take long.
func execTimeout(op string) time.Duration {
	if op == ExecReady || op == ExecPassword {
		return 30 * time.Second
	}
	return apps.DataStreamTimeout
}

func (a *Agent) dbRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /socket", a.handleSocket)
	mux.HandleFunc("POST /exec", a.handleExec)
	mux.HandleFunc("POST /tls", a.handleTLS)
}

// handleTLS gives the new TLS folder tls/A.new of a database (made by the
// app service: its engine's TLS files and nothing else) to the id N of
// the app user's namespace (#240). Nothing is followed: chown changes the
// folder and the engines' file names that are in it, never what a link
// points to.
func (a *Agent) handleTLS(rw http.ResponseWriter, r *http.Request) {
	app := r.URL.Query().Get("app")
	owner, err := strconv.ParseInt(r.URL.Query().Get("owner"), 10, 64)
	if err != nil || owner < 1 || owner >= int64(MaxApps)*IDsPerApp+1 || !apps.ValidApp(app) || a.Work == "" {
		writeError(rw, errorf(statusBadRequest, "not the TLS folder of a database"))
		return
	}
	dir := filepath.Join(a.Work, dirTLS, app+".new")
	id := strconv.FormatInt(owner, 10)
	args := []string{"unshare", "chown", "--no-dereference", id + ":" + id, "--", dir}
	for _, f := range tlsFiles() {
		if _, err := os.Lstat(filepath.Join(dir, f)); err == nil {
			args = append(args, filepath.Join(dir, f))
		}
	}
	if _, err := a.Podman.Run(r.Context(), time.Minute, args...); err != nil {
		writeError(rw, errorf(statusUnavailable, "%v", err))
		return
	}
	writeJSON(rw, struct{}{})
}

// tlsFiles are the names the files of a TLS folder may have: those of
// every engine (the request does not name the engine).
func tlsFiles() []string {
	var out []string
	for _, name := range dbengine.Names() {
		e, _ := dbengine.Get(name)
		for _, f := range e.TLSFiles() {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

func (a *Agent) handleSocket(rw http.ResponseWriter, r *http.Request) {
	app := r.URL.Query().Get("app")
	owner, err := strconv.ParseInt(r.URL.Query().Get("owner"), 10, 64)
	if err != nil || owner < 1 || owner >= int64(MaxApps)*IDsPerApp+1 || !apps.ValidApp(app) || a.Work == "" {
		writeError(rw, errorf(statusBadRequest, "not the socket folder of a database"))
		return
	}
	dir := filepath.Join(a.Work, dirSockets, app+".new")
	id := strconv.FormatInt(owner, 10)
	if _, err := a.Podman.Run(r.Context(), time.Minute, "unshare", "chown", "--no-dereference", id+":"+id, "--", dir); err != nil {
		writeError(rw, errorf(statusUnavailable, "%v", err))
		return
	}
	writeJSON(rw, struct{}{})
}

func (a *Agent) handleExec(rw http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name, op := q.Get("name"), q.Get("op")
	e, ok := dbengine.Get(q.Get("engine"))
	cmdline := engineCommand(e, op)
	if !ok || !validContainerName(name) || len(cmdline) == 0 {
		writeError(rw, errorf(statusBadRequest, "not a command of a database"))
		return
	}
	takesInput := op == ExecRestore || op == ExecPassword
	args := []string{"exec"}
	if takesInput {
		args = append(args, "--interactive")
	}
	args = append(args, "--user", e.User, "--", name)
	args = append(args, cmdline...)
	ctx, cancel := context.WithTimeout(r.Context(), execTimeout(op))
	defer cancel()
	cmd := a.Podman.Command(ctx, args...)
	cmd.WaitDelay = 5 * time.Second
	if takesInput {
		cmd.Stdin = r.Body
	}
	errs := &errorCounter{}
	cmd.Stderr = errs
	rw.Header().Set("Trailer", trailerExit+", "+trailerErrors)
	rw.Header().Set("Content-Type", "application/octet-stream")
	bw := bufio.NewWriterSize(rw, 256<<10)
	if op == ExecDump {
		cmd.Stdout = bw
	}
	exit := 0
	if err := cmd.Run(); err != nil {
		exit = -1
		var ee interface{ ExitCode() int }
		if errors.As(err, &ee) && ee.ExitCode() > 0 {
			exit = ee.ExitCode()
		}
	}
	if err := bw.Flush(); err != nil {
		panic(http.ErrAbortHandler)
	}
	rw.Header().Set(trailerExit, strconv.Itoa(exit))
	rw.Header().Set(trailerErrors, strconv.Itoa(errs.n))
}

// errorCounter counts the lines of a command's standard error that report
// an error, and keeps nothing of them.
type errorCounter struct {
	n    int
	line []byte
}

func (c *errorCounter) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' {
			c.count()
			continue
		}
		if len(c.line) < 4096 {
			c.line = append(c.line, b)
		}
	}
	return len(p), nil
}

func (c *errorCounter) count() {
	if bytes.Contains(c.line, []byte("ERROR")) || bytes.Contains(c.line, []byte("FATAL")) {
		c.n++
	}
	c.line = c.line[:0]
}

// prepareSocket has the agent give a new socket folder to owner.
func (c *agentClient) prepareSocket(ctx context.Context, app string, owner int64) error {
	q := url.Values{"app": {app}, "owner": {strconv.FormatInt(owner, 10)}}
	return c.dataStream(ctx, "/socket?"+q.Encode(), nil, nil, nil)
}

// prepareTLS has the agent give a new TLS folder to owner.
func (c *agentClient) prepareTLS(ctx context.Context, app string, owner int64) error {
	q := url.Values{"app": {app}, "owner": {strconv.FormatInt(owner, 10)}}
	return c.dataStream(ctx, "/tls?"+q.Encode(), nil, nil, nil)
}

// exec runs a command of an engine through the agent.
func (c *agentClient) exec(ctx context.Context, name, engine, op string, in io.Reader, out io.Writer) (ExecResult, error) {
	q := url.Values{"name": {name}, "engine": {engine}, "op": {op}}
	var res ExecResult
	err := c.dataStream(ctx, "/exec?"+q.Encode(), in, out, &res)
	return res, err
}

// dataStream sends in as the body of a request to the agent, copies the
// answer to out, and reads the exit trailers into res.
func (c *agentClient) dataStream(ctx context.Context, path string, in io.Reader, out io.Writer, res *ExecResult) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://agent"+path, in)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("the app runtime does not answer (systemctl status ownpanel-apps-runtime): %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return errors.New(strings.TrimSpace(string(text)))
	}
	if out == nil {
		out = io.Discard
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		return fmt.Errorf("the answer of the app runtime broke off: %w", err)
	}
	if res == nil {
		return nil
	}
	exit, err1 := strconv.Atoi(resp.Trailer.Get(trailerExit))
	n, err2 := strconv.Atoi(resp.Trailer.Get(trailerErrors))
	if err1 != nil || err2 != nil {
		return errors.New("the command broke off")
	}
	res.Exit, res.Errors = exit, n
	return nil
}
