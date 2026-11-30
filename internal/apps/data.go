package apps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
)

// Persistent data of apps (#147). Every app has one folder on the app disk
// that outlives its versions: it is mounted into every version of the app
// at DataPath, both the old and the new version see it while one replaces
// the other, and it stays until the panel removes it (when the site is
// deleted). Its size is limited by a quota of its own, which only root
// sets (deploy/ownpanel-apps-setup); the service asks for the limits.
//
// Socket endpoints (next to those of apps.go):
//
//	GET    /data                   []Data: every app that has a data folder
//	GET    /data/{app}             Data
//	PUT    /data/{app}/limit       body DataLimit → Data
//	DELETE /data/{app}             204: remove the data (no version of the
//	                               app may be known any more)
//	GET    /data/{app}/archive     the data as a tar stream (DataPrefix)
//	PUT    /data/{app}/archive     body: a tar stream → Data: replace the
//	                               data with it (the app's versions stop
//	                               for the moment the folders are swapped)
//
// The tar stream is format 1 of package internal/apps/appdata (see its
// package comment): DataPrefix/<app>/files/… with the app's files, a
// format marker, the key of the data and the owners file last.
const (
	PathData = "/data"
	// DataPath is where an app finds its data.
	DataPath = "/data"
	// DataPrefix is the top folder of a data stream (and of the data in
	// backups).
	DataPrefix = "app-data"
	// MinDataBytes is the smallest limit of an app's data; DefaultDataBytes
	// what a new app gets at most (less when the room is short).
	MinDataBytes     = 16 << 20
	DefaultDataBytes = 1 << 30
)

// Data is the data folder of one app.
type Data struct {
	App string `json:"app"`
	// Key is the DataKey of the specs the data belongs to (Spec.DataKey).
	Key string `json:"key,omitempty"`
	// CreatedAt is when the data was made (RFC 3339; empty if not known).
	CreatedAt string `json:"created_at,omitempty"`
	// UsedBytes and Files are what it holds, LimitBytes how much it may.
	UsedBytes  int64 `json:"used_bytes"`
	LimitBytes int64 `json:"limit_bytes"`
	// Files is how many files and folders it holds, FilesLimit how many
	// it may (DataFilesLimit of the limit).
	Files      int64 `json:"files"`
	FilesLimit int64 `json:"files_limit"`
	// State is DataReady, DataNew (no version ran yet, nothing is on the
	// disk) or DataRestoring.
	State string `json:"state"`
	// Message says what went wrong last (a restore that failed).
	Message string `json:"message,omitempty"`
	// Engine is the engine of the database whose data it is (#241), ""
	// for an app (or when no version of it is known): the files of a
	// running database are backed up as its dump, never copied.
	Engine string `json:"engine,omitempty"`
}

// States of an app's data (Data.State).
const (
	DataReady     = "ready"
	DataNew       = "new"
	DataRestoring = "restoring"
)

// DataFilesLimit is how many files and folders data of limit bytes may
// hold: one per 16 KB, at least 1000, so the data of every app together
// cannot use up the files of the app disk.
func DataFilesLimit(limit int64) int64 { return limit/16384 + 1000 }

// DataLimit is a new limit of an app's data.
type DataLimit struct {
	LimitBytes int64 `json:"limit_bytes"`
}

var dataKeyRe = regexp.MustCompile(`^[0-9a-z]{1,64}$`)

// ValidDataKey tells whether s can be a Spec.DataKey ("" is allowed: no key).
func ValidDataKey(s string) bool { return s == "" || dataKeyRe.MatchString(s) }

// DataOwnersName is the name of the owners file of app in a data stream
// (its last entry, see internal/apps/appdata).
func DataOwnersName(app string) string { return DataPrefix + "/" + app + "/owners" }

func dataPath(app, rest string) (string, error) {
	if !ValidApp(app) {
		return "", errors.New("the app name is not valid")
	}
	return PathData + "/" + app + rest, nil
}

// DataList returns the data folders of every app.
func (c *Client) DataList(ctx context.Context) ([]Data, error) {
	var out []Data
	err := c.json(ctx, http.MethodGet, PathData, nil, &out)
	return out, err
}

// Data returns the data folder of app.
func (c *Client) Data(ctx context.Context, app string) (Data, error) {
	p, err := dataPath(app, "")
	if err != nil {
		return Data{}, err
	}
	var out Data
	err = c.json(ctx, http.MethodGet, p, nil, &out)
	return out, err
}

// SetDataLimit sets how much app's data may hold.
func (c *Client) SetDataLimit(ctx context.Context, app string, bytes int64) (Data, error) {
	p, err := dataPath(app, "/limit")
	if err != nil {
		return Data{}, err
	}
	var out Data
	err = c.json(ctx, http.MethodPut, p, DataLimit{LimitBytes: bytes}, &out)
	return out, err
}

// RemoveData removes app's data. Unknown apps are fine.
func (c *Client) RemoveData(ctx context.Context, app string) error {
	p, err := dataPath(app, "")
	if err != nil {
		return err
	}
	err = c.json(ctx, http.MethodDelete, p, nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// DataArchive writes app's data as a tar stream (see PathData) to w. The
// stream comes from the app's own files: check it (appdata.Check) before
// trusting anything in it. A stream that broke off is an error.
func (c *Client) DataArchive(ctx context.Context, app string, w io.Writer) error {
	p, err := dataPath(app, "/archive")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := c.transfer(ctx, http.MethodGet, p, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("app service: the data broke off: %w", err)
	}
	return nil
}

// RestoreData replaces app's data with the tar stream r (see PathData).
func (c *Client) RestoreData(ctx context.Context, app string, r io.Reader) (Data, error) {
	p, err := dataPath(app, "/archive")
	if err != nil {
		return Data{}, err
	}
	resp, err := c.transfer(ctx, http.MethodPut, p, r)
	if err != nil {
		return Data{}, err
	}
	defer resp.Body.Close()
	var out Data
	if err := decodeAnswer(resp.Body, &out); err != nil {
		return Data{}, err
	}
	return out, nil
}

// transfer is a request for a long transfer: no overall time limit (the
// caller's context bounds it), a body that is sent as it is read.
func (c *Client) transfer(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://app-service"+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-tar")
	}
	resp, err := c.stream().Do(req)
	if err != nil {
		return nil, fmt.Errorf("app service: %w", err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, answerError(resp)
	}
	return resp, nil
}

// DataStreamTimeout bounds one transfer of an app's data.
const DataStreamTimeout = 6 * time.Hour
