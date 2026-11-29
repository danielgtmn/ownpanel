package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client is the panel's side of the app service's socket. The service runs
// other people's code, so nothing it answers is trusted: answers are
// limited in size, and the log is text for people, never interpreted.
type Client struct {
	hc *http.Client
}

const (
	// maxAnswerBytes bounds a JSON answer and an error text.
	maxAnswerBytes = 1 << 20
	// A version starts within the request (its container is made and
	// started), which may take a while on a busy server.
	requestTimeout = 2 * time.Minute
	dialTimeout    = 3 * time.Second
)

// NewClient returns a client for the service listening on the Unix socket
// at path.
func NewClient(path string) *Client {
	return &Client{hc: &http.Client{
		Timeout: requestTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				d := net.Dialer{Timeout: dialTimeout}
				return d.DialContext(ctx, "unix", path)
			},
			MaxIdleConns:    4,
			IdleConnTimeout: 30 * time.Second,
		},
	}}
}

// Error is an answer of the service that is not a success. Message is
// meant for people.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// IsNotFound tells whether err says the service does not know the version
// (or the image).
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// IsUnavailable tells whether err says apps cannot run on this server right
// now (Status says why).
func IsUnavailable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusServiceUnavailable
}

func (c *Client) request(ctx context.Context, method, path string, in any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://app-service"+path, body)
	if err != nil {
		return nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("app service: %w", err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		msg := strings.TrimSpace(strings.Map(printable, strings.ToValidUTF8(string(text), "?")))
		if msg == "" {
			msg = "the app service answered " + resp.Status
		}
		return nil, &Error{Status: resp.StatusCode, Message: msg}
	}
	return resp, nil
}

// printable keeps an error text of the service to one line of plain text.
func printable(r rune) rune {
	if r == '\n' || r == '\t' {
		return ' '
	}
	if r < 0x20 || r == 0x7f {
		return -1
	}
	return r
}

func (c *Client) json(ctx context.Context, method, path string, in, out any) error {
	resp, err := c.request(ctx, method, path, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswerBytes)).Decode(out); err != nil {
		return fmt.Errorf("app service: unreadable answer: %w", err)
	}
	return nil
}

func versionPath(app, version, rest string) (string, error) {
	if !ValidApp(app) {
		return "", errors.New("the app name is not valid")
	}
	if !ValidVersion(version) {
		return "", errors.New("the version is not valid")
	}
	return PathApps + "/" + app + "/" + version + rest, nil
}

// Status asks the service whether apps can run and with which limits.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	err := c.json(ctx, http.MethodGet, PathStatus, nil, &st)
	return st, err
}

// Images lists the images the service holds.
func (c *Client) Images(ctx context.Context) ([]Image, error) {
	var out []Image
	err := c.json(ctx, http.MethodGet, PathImages, nil, &out)
	return out, err
}

// List returns every version the service knows, by app and version.
func (c *Client) List(ctx context.Context) ([]Instance, error) {
	var out []Instance
	err := c.json(ctx, http.MethodGet, PathApps, nil, &out)
	return out, err
}

// Run makes version of app run as spec says: it is started when it is new
// or stopped, and replaced when it runs with another spec. It answers once
// the container was started (or could not be).
func (c *Client) Run(ctx context.Context, app, version string, spec Spec) (Instance, error) {
	p, err := versionPath(app, version, "")
	if err != nil {
		return Instance{}, err
	}
	var in Instance
	err = c.json(ctx, http.MethodPut, p, spec, &in)
	return in, err
}

// Get returns the state of a version.
func (c *Client) Get(ctx context.Context, app, version string) (Instance, error) {
	p, err := versionPath(app, version, "")
	if err != nil {
		return Instance{}, err
	}
	var in Instance
	err = c.json(ctx, http.MethodGet, p, nil, &in)
	return in, err
}

// Stop stops a version; the service keeps it, stopped, also across
// restarts.
func (c *Client) Stop(ctx context.Context, app, version string) (Instance, error) {
	p, err := versionPath(app, version, "/stop")
	if err != nil {
		return Instance{}, err
	}
	var in Instance
	err = c.json(ctx, http.MethodPost, p, nil, &in)
	return in, err
}

// Start runs a stopped version again with the spec it had.
func (c *Client) Start(ctx context.Context, app, version string) (Instance, error) {
	p, err := versionPath(app, version, "/start")
	if err != nil {
		return Instance{}, err
	}
	var in Instance
	err = c.json(ctx, http.MethodPost, p, nil, &in)
	return in, err
}

// Remove stops a version and forgets it, its log included; the last
// version of an app takes the app's folder with it. Unknown versions are
// fine.
func (c *Client) Remove(ctx context.Context, app, version string) error {
	p, err := versionPath(app, version, "")
	if err != nil {
		return err
	}
	err = c.json(ctx, http.MethodDelete, p, nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// Forget stops a version and forgets it like Remove, but the image it
// keeps stays kept: the version can be run again later (Run with the same
// image). Unknown versions are fine.
func (c *Client) Forget(ctx context.Context, app, version string) error {
	p, err := versionPath(app, version, "?keep=image")
	if err != nil {
		return err
	}
	err = c.json(ctx, http.MethodDelete, p, nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// Log returns the last bytes of a version's log (0 for the default). It is
// what the app printed, with the values of Spec.Secrets blanked out: show
// it as text, never interpret it.
func (c *Client) Log(ctx context.Context, app, version string, bytes int) (string, error) {
	p, err := versionPath(app, version, "/log")
	if err != nil {
		return "", err
	}
	if bytes > 0 {
		p += "?" + url.Values{"bytes": {strconv.Itoa(bytes)}}.Encode()
	}
	resp, err := c.request(ctx, http.MethodGet, p, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxLogTail+1))
	if err != nil {
		return "", fmt.Errorf("app service: %w", err)
	}
	return string(data), nil
}
