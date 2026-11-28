package build

import (
	"errors"
	"strings"
	"testing"
)

func TestCleanFolder(t *testing.T) {
	good := map[string]string{
		"":                   "",
		".":                  "",
		"./":                 "",
		"  ":                 "",
		"apps/web":           "apps/web",
		"apps/web/":          "apps/web",
		"./apps/web":         "apps/web",
		" apps/web ":         "apps/web",
		"site":               "site",
		"packages/my.app_v2": "packages/my.app_v2",
		".github-pages":      ".github-pages",
		"a/b-c/d":            "a/b-c/d",
	}
	for in, want := range good {
		got, err := CleanFolder(in)
		if err != nil || got != want {
			t.Errorf("CleanFolder(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		"/apps/web", "/", "//", "../x", "apps/../web", "apps/..", "..", "apps/./web", "apps//web", "-rf", "apps/-x",
		"apps/web\x00", "apps\\web", "apps web", "apps/$(id)", "apps/`id`", "apps;rm", "a'b", "a\"b", "a\nb", "a\tb",
		"ä/web", "apps/wéb", ".git", "apps/.GIT/x", "~/x", "apps/*", "apps/?", "a|b", "a&b", "a>b", "C:/x", "%2e%2e",
		strings.Repeat("a/", MaxFolderDepth) + "a",
		strings.Repeat("a", MaxFolderName+1),
		strings.Repeat("abcdefghi/", 20) + "x",
	}
	for _, in := range bad {
		got, err := CleanFolder(in)
		if err == nil {
			t.Errorf("CleanFolder(%q) = %q, want an error", in, got)
		} else if !errors.Is(err, ErrFolder) {
			t.Errorf("CleanFolder(%q): %v does not wrap ErrFolder", in, err)
		}
	}
}

func FuzzCleanFolder(f *testing.F) {
	for _, s := range []string{"apps/web", "../x", "a//b", "-x", ".git", "a/b/c/d/e/f/g/h/i"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got, err := CleanFolder(in)
		if err != nil {
			return
		}
		if got == "" {
			return
		}
		again, err := CleanFolder(got)
		if err != nil || again != got {
			t.Fatalf("CleanFolder(%q) = %q is not stable: %q, %v", in, got, again, err)
		}
		if strings.HasPrefix(got, "/") || strings.Contains(got, "..") && strings.Contains("/"+got+"/", "/../") {
			t.Fatalf("CleanFolder(%q) = %q leaves the tree", in, got)
		}
		for _, c := range got {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-/", c)) {
				t.Fatalf("CleanFolder(%q) = %q has %q", in, got, c)
			}
		}
	})
}

func TestOutputIn(t *testing.T) {
	cases := []struct{ folder, output, want string }{
		{"", "dist", "dist"},
		{"", ".", "."},
		{"apps/web", "dist", "apps/web/dist"},
		{"apps/web", ".", "apps/web"},
		{"apps/web/", "out/site", "apps/web/out/site"},
	}
	for _, c := range cases {
		got, err := OutputIn(c.folder, c.output)
		if err != nil || got != c.want {
			t.Errorf("OutputIn(%q, %q) = %q, %v; want %q", c.folder, c.output, got, err, c.want)
		}
	}
	for _, c := range [][2]string{{"../x", "dist"}, {"apps/web", "../../etc"}, {"apps/web", "/abs"}, {"apps/web", ""}} {
		if got, err := OutputIn(c[0], c[1]); err == nil {
			t.Errorf("OutputIn(%q, %q) = %q, want an error", c[0], c[1], got)
		}
	}
}
