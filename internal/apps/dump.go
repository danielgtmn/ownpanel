package apps

import (
	"context"
	"errors"
	"io"
	"net/http"
)

// Dumps of databases (#239): an app whose versions have a Spec.Engine is a
// database server; the service runs the engine's dump in its running
// version and streams it, and reads one back into it. The dump is the
// database's own content: the panel stores it, never interprets it.

func dumpPath(app string) (string, error) {
	if !ValidApp(app) {
		return "", errors.New("the app name is not valid")
	}
	return PathApps + "/" + app + "/" + DumpVersion, nil
}

// Dump streams the engine's dump of the running version of the database
// app. A dump that breaks off ends with an error from the reader; the
// caller closes it.
func (c *Client) Dump(ctx context.Context, app string) (io.ReadCloser, error) {
	p, err := dumpPath(app)
	if err != nil {
		return nil, err
	}
	resp, err := c.transfer(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// Restore reads a dump of the database app's engine from r into its
// running version.
func (c *Client) Restore(ctx context.Context, app string, r io.Reader) error {
	p, err := dumpPath(app)
	if err != nil {
		return err
	}
	resp, err := c.transfer(ctx, http.MethodPut, p, r)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))
	return resp.Body.Close()
}
