package github_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/github"
	"github.com/danielgtmn/ownpanel/internal/github/githubtest"
)

func TestIsFolder(t *testing.T) {
	srv, c, repo, tok := installed(t, map[string]string{"contents": "read", "metadata": "read"})
	ctx := context.Background()
	sha := srv.SetTree(repo, "main", map[string]githubtest.File{
		"package.json":            {Body: "{}"},
		"apps/web/package.json":   {Body: "{}"},
		"apps/web/src/index.html": {Body: "x"},
		"apps/link":               {Link: "web"},
	})
	for path, want := range map[string]bool{
		"apps": true, "apps/web": true, "apps/web/src": true,
		"package.json": false, "apps/web/package.json": false, "apps/link": false, "apps/missing": false, "nope": false,
	} {
		got, err := c.IsFolder(ctx, tok, "acme", "site", sha, path)
		if err != nil || got != want {
			t.Errorf("IsFolder(%q) = %v, %v; want %v", path, got, err, want)
		}
	}
	for _, bad := range []string{"", "/apps", "apps/", "../x", "apps/../x", "apps//web"} {
		if _, err := c.IsFolder(ctx, tok, "acme", "site", sha, bad); !errors.Is(err, github.ErrInvalid) {
			t.Errorf("IsFolder(%q): %v, want ErrInvalid", bad, err)
		}
	}
	if _, err := c.IsFolder(ctx, tok, "acme", "site", "main", "apps"); !errors.Is(err, github.ErrInvalid) {
		t.Errorf("not a commit id: %v", err)
	}
	if got, err := c.IsFolder(ctx, tok, "acme", "site", strings.Repeat("a", 40), "apps"); err != nil || got {
		t.Errorf("unknown commit: %v, %v", got, err)
	}
	if _, err := c.IsFolder(ctx, github.Token{}, "acme", "site", sha, "apps"); !errors.Is(err, github.ErrUnauthorized) {
		t.Errorf("no token: %v", err)
	}
}
