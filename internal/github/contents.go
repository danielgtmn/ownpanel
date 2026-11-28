package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// IsFolder tells whether path is a folder in the commit sha of a
// repository the token may read (contents: read). path is relative to the
// root of the repository, names separated by "/", and must already be
// checked by the caller (build.CleanFolder); it is escaped name by name
// all the same. A path that does not exist, or is a file, a link or a
// submodule, is false without an error.
//
// GitHub answers a folder with the list of what is in it (a JSON array, at
// most 1000 entries) and anything else with one object; only which of the
// two it is is looked at.
func (c *Client) IsFolder(ctx context.Context, token Token, owner, name, sha, path string) (bool, error) {
	if token.value == "" {
		return false, &Error{Kind: ErrUnauthorized}
	}
	base, err := repoPath(owner, name)
	if err != nil {
		return false, err
	}
	if !validSHA(sha) {
		return false, &Error{Kind: ErrInvalid, Message: "not a commit id"}
	}
	if path == "" || strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") {
		return false, &Error{Kind: ErrInvalid, Message: "not a folder"}
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if p == "" || p == "." || p == ".." {
			return false, &Error{Kind: ErrInvalid, Message: "not a folder"}
		}
		parts[i] = url.PathEscape(p)
	}
	var raw json.RawMessage
	_, err = c.do(ctx, http.MethodGet, base+"/contents/"+strings.Join(parts, "/"), url.Values{"ref": {sha}},
		"Bearer "+token.value, nil, &raw, http.StatusOK)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")), nil
}
