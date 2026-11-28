package build

import (
	"bytes"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// CheckDockerfile refuses a Dockerfile that asks for what builds may not
// do. The steps of a Dockerfile run like a build command, in the same
// container limits; what is refused here are the options that would reach
// past them:
//
//   - RUN --network (e.g. the server's own network), RUN --security
//     (insecure mode), RUN --device, and every other option of RUN but
//     --mount=type=secret: bind and cache mounts are resolved on the server
//     by the container runtime, outside the container, and several of its
//     versions had bugs that let them reach other folders of the build user
//     (CVE-2024-1753, CVE-2024-9675);
//   - ADD of a Git repository (the runtime would run git on the server);
//   - parser directives (escape, syntax, …): only the default escape
//     character is understood here.
//
// It reads the file the way the container runtime's parser does (Buildah's,
// openshift/imagebuilder: a byte-order mark at the start is dropped,
// comment and empty lines inside a continuation are skipped, continued
// lines are joined without a space, flags may be quoted and escaped).
// Behind that, a backstop looks at every word of every physical and every
// joined line, quotes and backslashes removed, wherever it is: a word that
// starts with --network, --security or --device, or a --mount other than a
// secret, refuses the file. A file a different parser would read otherwise
// is therefore refused rather than passed. The messages name the line and
// the option, never other content.
func CheckDockerfile(data []byte) error {
	switch {
	case len(data) > MaxDockerfileBytes:
		return dockerfileErrorf(0, "the Dockerfile is larger than %d KB", MaxDockerfileBytes>>10)
	case !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0:
		return dockerfileErrorf(0, "the Dockerfile is not text")
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}

	// Parser directives come first; any comment that looks like one before
	// the first instruction is refused, whatever its key.
	for i, raw := range lines {
		l := strings.TrimLeftFunc(raw, unicode.IsSpace)
		if l == "" {
			continue
		}
		if !strings.HasPrefix(l, "#") {
			break
		}
		if m := directiveRe.FindStringSubmatch(strings.ToLower(l)); m != nil {
			return dockerfileErrorf(i+1, "the parser directive %q is not supported; remove it", m[1])
		}
	}

	logical, err := joinLines(lines)
	if err != nil {
		return err
	}
	for _, l := range logical {
		if err := checkInstruction(l.text, l.line); err != nil {
			return err
		}
	}
	// The backstop.
	for i, raw := range lines {
		if err := checkWords(raw, i+1); err != nil {
			return err
		}
	}
	for _, l := range logical {
		if err := checkWords(l.text, l.line); err != nil {
			return err
		}
	}
	return nil
}

var (
	directiveRe    = regexp.MustCompile(`^#[ \t]*([a-z0-9_-]+)[ \t]*=`)
	continuationRe = regexp.MustCompile(`\\[ \t]*$`)
	commentRe      = regexp.MustCompile(`^#.*$`)
)

type logicalLine struct {
	text string
	line int
}

// joinLines joins continued lines as imagebuilder's parser does.
func joinLines(lines []string) ([]logicalLine, error) {
	var out []logicalLine
	for i := 0; i < len(lines); i++ {
		start := i + 1
		line := commentRe.ReplaceAllString(strings.TrimLeftFunc(lines[i], unicode.IsSpace), "")
		cont := continuationRe.MatchString(line)
		line = continuationRe.ReplaceAllString(line, "")
		if !cont && line == "" {
			continue
		}
		for cont && i+1 < len(lines) {
			i++
			raw := lines[i]
			if commentRe.ReplaceAllString(strings.TrimLeftFunc(raw, unicode.IsSpace), "") == "" {
				continue // an empty continuation line
			}
			raw = commentRe.ReplaceAllString(raw, "")
			cont = continuationRe.MatchString(raw)
			line += continuationRe.ReplaceAllString(raw, "")
		}
		out = append(out, logicalLine{line, start})
	}
	return out, nil
}

// splitInstruction returns an instruction's name (lower case), its flags
// (quotes and escapes resolved, as the runtime's parser reads them) and the
// rest.
func splitInstruction(line string) (cmd string, flags []string, rest string) {
	f := strings.TrimSpace(line)
	if i := strings.IndexAny(f, " \t\v\f\r"); i >= 0 {
		cmd, rest = f[:i], f[i:]
	} else {
		cmd, rest = f, ""
	}
	cmd = strings.ToLower(cmd)
	rest, flags = builderFlags(rest)
	return cmd, flags, strings.TrimSpace(rest)
}

// builderFlags is imagebuilder's extractBuilderFlags.
func builderFlags(line string) (string, []string) {
	const (
		inSpaces = iota
		inWord
		inQuote
	)
	var words []string
	phase := inSpaces
	word := ""
	quote := rune(0)
	blankOK := false
	var ch rune
	for pos := 0; pos <= len(line); pos++ {
		if pos != len(line) {
			ch = rune(line[pos])
		}
		if phase == inSpaces {
			if pos == len(line) {
				break
			}
			if unicode.IsSpace(ch) {
				continue
			}
			if ch != '-' || pos+1 == len(line) || line[pos+1] != '-' {
				return line[pos:], words
			}
			phase = inWord
		}
		if (phase == inWord || phase == inQuote) && pos == len(line) {
			if word != "--" && (blankOK || len(word) > 0) {
				words = append(words, word)
			}
			break
		}
		if phase == inWord {
			if unicode.IsSpace(ch) {
				phase = inSpaces
				if word == "--" {
					return line[pos:], words
				}
				if blankOK || len(word) > 0 {
					words = append(words, word)
				}
				word = ""
				blankOK = false
				continue
			}
			if ch == '\'' || ch == '"' {
				quote = ch
				blankOK = true
				phase = inQuote
				continue
			}
			if ch == '\\' {
				if pos+1 == len(line) {
					continue
				}
				pos++
				ch = rune(line[pos])
			}
			word += string(ch)
			continue
		}
		if phase == inQuote {
			if ch == quote {
				phase = inWord
				continue
			}
			if ch == '\\' {
				if pos+1 == len(line) {
					phase = inWord
					continue
				}
				pos++
				ch = rune(line[pos])
			}
			word += string(ch)
		}
	}
	return "", words
}

// checkInstruction checks one instruction: its flags and, for ADD, its
// sources. ONBUILD checks the instruction it holds.
func checkInstruction(text string, line int) error {
	cmd, flags, rest := splitInstruction(text)
	if cmd == "onbuild" {
		if rest == "" {
			return nil
		}
		return checkInstruction(rest, line)
	}
	switch cmd {
	case "run":
		for _, f := range flags {
			name, value, _ := strings.Cut(strings.TrimPrefix(f, "--"), "=")
			if strings.EqualFold(name, "mount") {
				if err := checkMount(value, line); err != nil {
					return err
				}
				continue
			}
			return dockerfileErrorf(line, "RUN --%s is not allowed in builds on this server", strings.ToLower(name))
		}
	case "add":
		for _, f := range flags {
			name, _, _ := strings.Cut(strings.TrimPrefix(f, "--"), "=")
			if strings.EqualFold(name, "keep-git-dir") {
				return dockerfileErrorf(line, "ADD --keep-git-dir is not allowed in builds on this server")
			}
		}
		for _, a := range strings.Fields(rest) {
			low := strings.ToLower(strings.Trim(a, `"[],`))
			if strings.HasPrefix(low, "git@") || strings.HasPrefix(low, "git://") || strings.HasPrefix(low, "ssh://") ||
				((strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")) && (strings.HasSuffix(low, ".git") || strings.Contains(low, ".git#"))) {
				return dockerfileErrorf(line, "ADD of a Git repository is not allowed in builds on this server; clone it in a RUN step instead")
			}
		}
	}
	return nil
}

// checkWords is the backstop: every word of a line, with quotes and
// backslashes removed.
func checkWords(text string, line int) error {
	clean := strings.NewReplacer(`"`, " ", `'`, " ", `\`, "", "`", "").Replace(text)
	for _, w := range strings.Fields(clean) {
		low := strings.ToLower(w)
		for _, opt := range []string{"--network", "--security", "--device"} {
			if strings.HasPrefix(low, opt) {
				return dockerfileErrorf(line, "%s is not allowed in builds on this server", opt)
			}
		}
		if strings.HasPrefix(low, "--mount") {
			value, ok := strings.CutPrefix(w[len("--mount"):], "=")
			if !ok {
				return dockerfileErrorf(line, "--mount is only allowed as --mount=type=secret,id=NAME")
			}
			if err := checkMount(value, line); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkMount allows only type=secret with plain options.
func checkMount(value string, line int) error {
	typ := "bind"
	opts := strings.Split(value, ",")
	for _, opt := range opts {
		if k, v, _ := strings.Cut(opt, "="); strings.EqualFold(k, "type") {
			typ = strings.ToLower(v)
		}
	}
	if typ != "secret" {
		return dockerfileErrorf(line, "RUN --mount=type=%s is not allowed in builds on this server (only type=secret is)", typ)
	}
	for _, opt := range opts {
		k, _, _ := strings.Cut(opt, "=")
		switch strings.ToLower(k) {
		case "type", "id", "target", "dst", "destination", "required", "mode", "uid", "gid":
		default:
			return dockerfileErrorf(line, "RUN --mount with the option %q is not allowed in builds on this server", strings.ToLower(k))
		}
	}
	return nil
}
