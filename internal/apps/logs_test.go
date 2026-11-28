package apps

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCleanLogText(t *testing.T) {
	for in, want := range map[string]string{
		"plain text":                        "plain text",
		"tab\tkept":                         "tab\tkept",
		"\x1b[1;31mred\x1b[0m":              "red",
		"\x1b]0;window title\x07after":      "after",
		"\x1b]8;;https://x.example\x1b\\a":  "a",
		"\x1bPdevice\x1b\\b":                "b",
		"\x1b(Bcharset":                     "charset",
		"\x1b7save\x1b8":                    "save",
		"\x1b[":                             "",
		"\x1b]unterminated title":           "",
		"\u009b31mc1 csi":                   "c1 csi",
		"\u009d0;t\u009cosc":                "osc",
		"cr\rover":                          "crover",
		"nul\x00bell\x07del\x7f":            "nulbelldel",
		"bad \xff\xfe utf8":                 "bad � utf8",
		"\u202eevil\u202c \u2066iso\u2069":  "evil iso",
		"emoji 🚀 and ümlaut":                "emoji 🚀 and ümlaut",
		"sep\u2028ara\u2029tors":            "separators",
		"zero\u200bwidth\u200c\u200d\ufeff": "zerowidth",
		"line\nbreak":                       "linebreak",
	} {
		got := CleanLogText(in)
		if got != want {
			t.Errorf("CleanLogText(%q) = %q, want %q", in, got, want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("not UTF-8: %q", got)
		}
	}
}

func TestCutAndMask(t *testing.T) {
	long := strings.Repeat("ä", MaxLogLine) // 2 bytes each
	got := CutLogText(long)
	if len(got) > MaxLogLine || !strings.HasSuffix(got, LogLineCut) || !utf8.ValidString(got) {
		t.Errorf("cut: %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	if CutLogText("short") != "short" {
		t.Error("a short line was cut")
	}
	if got := MarkCut("short"); got != "short"+LogLineCut {
		t.Errorf("mark: %q", got)
	}
	if got := MaskSecrets("abc abcdef xyz abcd", []string{"abc", "abcd", "abcdef", "abcd"}); got != "abc *** xyz ***" {
		t.Errorf("mask: %q", got)
	}
	// Overlapping secrets are blanked out together (review L3).
	for in, want := range map[string]string{
		"x abcdefghi y":   "x *** y",
		"defghiabcdef":    "***",
		"aaaaaaaa":        "***",
		"no secret here":  "no secret here",
		"abcdef-defghi z": "***-*** z",
	} {
		if got := MaskSecrets(in, []string{"abcdef", "defghi", "aaaa"}); got != want {
			t.Errorf("MaskSecrets(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitLogLine(t *testing.T) {
	if at, text, ok := SplitLogLine("2026-11-28T12:00:00.123Z hello world"); !ok || at != "2026-11-28T12:00:00.123Z" || text != "hello world" {
		t.Errorf("got %q %q %v", at, text, ok)
	}
	for _, bad := range []string{"", "hello world", "2026-11-28T12:00:00+01:00 x", "2026-11-28T12:00:00Z"} {
		if _, _, ok := SplitLogLine(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}
