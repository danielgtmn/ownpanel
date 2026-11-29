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
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// The agent's part of the apps' data (#147): it runs `ownpaneld app-data`
// in the app user's namespace (podman unshare), where the app user is
// root over the ids of its apps and over nothing else, so the service can
// read and write folders that belong to an app's ids without ever being
// root on the server. The folder is always data/<app> of the app disk, made
// here from the validated app name; the service names nothing else.

// AppDataCommand is the internal command that works on an app's data.
const AppDataCommand = "app-data"

// Operations on an app's data (POST /data/{op}?app=A&base=N).
const (
	dataOpPrepare = "prepare"
	dataOpPack    = "pack"
	dataOpUnpack  = "unpack"
	dataOpSwap    = "swap"
	dataOpRepair  = "repair"
	dataOpDrop    = "drop"
)

// dataTimeout bounds one operation.
const dataTimeout = apps.DataStreamTimeout

func (a *Agent) dataRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /data/{op}", a.handleData)
}

func (a *Agent) handleData(rw http.ResponseWriter, r *http.Request) {
	op, app := r.PathValue("op"), r.URL.Query().Get("app")
	base, err := strconv.ParseInt(r.URL.Query().Get("base"), 10, 64)
	if err != nil || base < 1 || (base-1)%IDsPerApp != 0 || base > int64(MaxApps)*IDsPerApp || !apps.ValidApp(app) || a.Work == "" {
		writeError(rw, errorf(statusBadRequest, "not data of an app"))
		return
	}
	switch op {
	case dataOpPrepare, dataOpPack, dataOpUnpack, dataOpSwap, dataOpRepair, dataOpDrop:
	default:
		writeError(rw, errorf(statusBadRequest, "unknown operation"))
		return
	}
	exe, err := os.Executable()
	if err != nil {
		writeError(rw, err)
		return
	}
	dir := filepath.Join(a.Work, dirData, app)
	ctx, cancel := context.WithTimeout(r.Context(), dataTimeout)
	defer cancel()
	args := []string{"unshare", exe, AppDataCommand, op, "-dir", dir, "-app", app, "-id-base", strconv.FormatInt(base, 10)}
	if op == dataOpPack {
		q := r.URL.Query()
		key := q.Get("key")
		maxBytes, err1 := strconv.ParseInt(q.Get("max_bytes"), 10, 64)
		maxEntries, err2 := strconv.Atoi(q.Get("max_entries"))
		if !apps.ValidDataKey(key) || err1 != nil || err2 != nil || maxBytes < 0 || maxEntries < 0 {
			writeError(rw, errorf(statusBadRequest, "not a budget of a copy"))
			return
		}
		args = append(args, "-key", key, "-max-bytes", strconv.FormatInt(maxBytes, 10), "-max-entries", strconv.Itoa(maxEntries))
	}
	cmd := a.Podman.Command(ctx, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &sandbox.LimitedBuffer{B: &stderr, N: 16 << 10}
	cmd.WaitDelay = 5 * time.Second
	if op != dataOpPack {
		if op == dataOpUnpack {
			cmd.Stdin = r.Body
		}
		if err := cmd.Run(); err != nil {
			writeError(rw, errorf(statusBadRequest, "%s", firstLine(stderr.String(), err)))
			return
		}
		writeJSON(rw, struct{}{})
		return
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		writeError(rw, err)
		return
	}
	if err := cmd.Start(); err != nil {
		writeError(rw, err)
		return
	}
	br := bufio.NewReaderSize(out, 64<<10)
	if _, err := br.Peek(1); err != nil {
		werr := cmd.Wait()
		writeError(rw, errorf(statusBadRequest, "%s", firstLine(stderr.String(), errors.Join(err, werr))))
		return
	}
	rw.Header().Set("Content-Type", "application/x-tar")
	rw.WriteHeader(http.StatusOK)
	_, cerr := io.Copy(rw, br)
	if werr := cmd.Wait(); werr != nil || cerr != nil {
		a.Log.Warn("copying the data of an app broke off", "app", app, "err", firstLine(stderr.String(), errors.Join(cerr, werr)))
		// The stream must not look complete.
		panic(http.ErrAbortHandler)
	}
}

func firstLine(s string, err error) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if s == "" && err != nil {
		s = err.Error()
	}
	return s
}

// dataPack copies an app's data through the agent within the budgets.
func (c *agentClient) dataPack(ctx context.Context, app string, idBase int64, o appdata.PackOptions, out io.Writer) error {
	return c.dataQuery(ctx, dataOpPack, app, idBase, url.Values{"key": {o.Key}, "max_bytes": {strconv.FormatInt(o.MaxBytes, 10)},
		"max_entries": {strconv.Itoa(o.MaxEntries)}}, nil, out)
}

// data runs an operation on an app's data through the agent. in is sent
// as the body, out receives the answer of pack.
func (c *agentClient) data(ctx context.Context, op, app string, idBase int64, in io.Reader, out io.Writer) error {
	return c.dataQuery(ctx, op, app, idBase, url.Values{}, in, out)
}

func (c *agentClient) dataQuery(ctx context.Context, op, app string, idBase int64, q url.Values, in io.Reader, out io.Writer) error {
	q.Set("app", app)
	q.Set("base", strconv.FormatInt(idBase, 10))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://agent/data/"+op+"?"+q.Encode(), in)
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
		return nil
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		return fmt.Errorf("the data of the app broke off: %w", err)
	}
	return nil
}
