package apps

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// What an app prints is untrusted: it may hold invalid UTF-8, terminal
// escape sequences, control characters and very long lines. The service
// cleans every line before it keeps it (CleanLogText) and blanks out the
// app's secrets; the panel cleans it again before it shows it.
//
// The log the service keeps of a version, and what Log and FollowLog
// return, is lines of
//
//	<time, RFC 3339 with nanoseconds, UTC> <text>\n
//
// where text holds no line break and no control character but tab.
const (
	// MaxLogLine is the longest text of a line that is kept; the rest of a
	// longer line is left out and the line ends in LogLineCut.
	MaxLogLine = 16 << 10
	// LogLineCut ends a line that was longer than MaxLogLine.
	LogLineCut = " …"
	// RawLogBytes is how much of a version's output the container runtime
	// holds before the service has taken it over: a small buffer, so the
	// output with its secrets in clear is not kept on disk for long.
	RawLogBytes = 1 << 20
)

// Usage is what a running version uses now, measured by the kernel for
// its control group (the app and the processes that run it, e.g. its
// user-space network).
type Usage struct {
	// MemoryBytes is memory in use, without file contents the kernel can
	// drop at any time.
	MemoryBytes int64 `json:"memory_bytes"`
	// CPUMillis is processor time per second, in thousandths of a CPU,
	// averaged since the previous measurement.
	CPUMillis int `json:"cpu_millis"`
	// Processes is the number of processes and threads.
	Processes int `json:"processes"`
	// At is when it was measured.
	At string `json:"at"`
}

// CleanLogText makes a line of an app's output safe to keep and show: it
// replaces invalid UTF-8 with U+FFFD and removes terminal escape sequences
// (ESC and the 8-bit CSI, OSC, DCS, SOS, PM and APC introducers with what
// they introduce), control characters but tab (carriage returns of
// progress bars and line breaks included, so a line stays one line), the
// characters that change the direction of text, the line and paragraph
// separators and the characters of no width.
func CleanLogText(s string) string {
	if isPlain(s) {
		return s
	}
	s = strings.ToValidUTF8(s, "�")
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == 0x1b: // ESC: the sequence it starts is left out
			i = skipEscape(s, i)
		case r == 0x9b: // CSI as one character
			i = skipCSI(s, i)
		case r == 0x9d || r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f: // OSC, DCS, SOS, PM, APC
			i = skipString(s, i)
		case r == '\t':
			b.WriteByte('\t')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
		case isBidiControl(r), isInvisible(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isPlain: printable ASCII and tab only, nothing to clean.
func isPlain(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 0x20 && c != '\t') || c >= 0x7f {
			return false
		}
	}
	return true
}

// isInvisible: line and paragraph separators (they break a line where it
// is shown) and characters of no width (they hide text or split words).
func isInvisible(r rune) bool {
	switch r {
	case 0x2028, 0x2029, 0x200b, 0x200c, 0x200d, 0xfeff:
		return true
	}
	return false
}

func isBidiControl(r rune) bool {
	switch {
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
		return true
	}
	return false
}

// skipEscape skips what follows an ESC at s[i:].
func skipEscape(s string, i int) int {
	if i >= len(s) {
		return i
	}
	switch s[i] {
	case '[':
		return skipCSI(s, i+1)
	case ']', 'P', 'X', '^', '_':
		return skipString(s, i+1)
	}
	// ESC, intermediate bytes, a final byte.
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
		i++
	}
	if i < len(s) && s[i] >= 0x30 && s[i] <= 0x7e {
		i++
	}
	return i
}

// skipCSI skips the parameters, intermediates and final byte of a control
// sequence.
func skipCSI(s string, i int) int {
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x3f {
		i++
	}
	if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
		i++
	}
	return i
}

// skipString skips a control string up to its end (BEL, ESC \ or ST); an
// unterminated one takes the rest of the line.
func skipString(s string, i int) int {
	for i < len(s) {
		switch {
		case s[i] == 0x07:
			return i + 1
		case s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\':
			return i + 2
		case strings.HasPrefix(s[i:], "\u009c"):
			return i + len("\u009c")
		}
		i++
	}
	return i
}

// CutLogText shortens text to at most MaxLogLine bytes (at a character
// boundary) and marks it with LogLineCut when it was longer.
func CutLogText(text string) string {
	if len(text) <= MaxLogLine {
		return text
	}
	return MarkCut(text)
}

// MarkCut marks text as the start of a longer line: it ends in LogLineCut
// and is at most MaxLogLine bytes long.
func MarkCut(text string) string {
	if strings.HasSuffix(text, LogLineCut) && len(text) <= MaxLogLine {
		return text
	}
	cut := min(len(text), MaxLogLine-len(LogLineCut))
	for cut > 0 && cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + LogLineCut
}

// MaskSecrets replaces every secret value of MinSecretMask bytes and more
// in text with ***. Every place a secret appears is found first, also where
// two secrets overlap; overlapping and touching places become one ***.
func MaskSecrets(text string, secrets []string) string {
	type span struct{ from, to int }
	var spans []span
	for _, v := range sortedSecrets(secrets) {
		for i := 0; i <= len(text)-len(v); {
			j := strings.Index(text[i:], v)
			if j < 0 {
				break
			}
			spans = append(spans, span{i + j, i + j + len(v)})
			i += j + 1
		}
	}
	if len(spans) == 0 {
		return text
	}
	slices.SortFunc(spans, func(a, b span) int { return a.from - b.from })
	var b strings.Builder
	at := 0
	for k := 0; k < len(spans); {
		from, to := spans[k].from, spans[k].to
		for k++; k < len(spans) && spans[k].from <= to; k++ {
			to = max(to, spans[k].to)
		}
		b.WriteString(text[at:from])
		b.WriteString("***")
		at = to
	}
	b.WriteString(text[at:])
	return b.String()
}

// sortedSecrets is the secrets long enough to mask, the longest first,
// each once.
func sortedSecrets(secrets []string) []string {
	out := make([]string, 0, len(secrets))
	seen := map[string]bool{}
	for _, s := range secrets {
		if len(s) >= MinSecretMask && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	// Insertion sort: a version has at most MaxEnvVars secrets.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && len(out[j]) > len(out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// SplitLogLine splits a line of a kept log into its time and text; ok is
// false when it is not one.
func SplitLogLine(line string) (at, text string, ok bool) {
	at, text, ok = strings.Cut(line, " ")
	if !ok || len(at) < 20 || len(at) > 40 || at[4] != '-' || at[len(at)-1] != 'Z' {
		return "", "", false
	}
	return at, text, true
}
