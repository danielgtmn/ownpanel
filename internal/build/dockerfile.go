package build

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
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
	_, err := ParseDockerfile(data)
	return err
}

// Dockerfile is what the build service needs of a checked Dockerfile.
type Dockerfile struct {
	// Bases are the images it builds on (FROM and COPY --from that name no
	// stage), each a reference to a registry, in order, without repeats.
	Bases []string
}

// MaxBaseImages bounds the images a Dockerfile builds on.
const MaxBaseImages = 16

// ParseDockerfile is CheckDockerfile, and returns what the build service
// needs of the file. Besides the options above, the images a Dockerfile
// builds on must be references to a registry or an earlier stage: the
// runtime would also read local "transports" (oci-archive:/…, dir:/…,
// containers-storage:[…]) on the server, as the build user, which would
// let a build read another site's finished image or an image being
// built; and a variable ($) could hide such a name, so none is allowed in
// FROM and COPY --from.
func ParseDockerfile(data []byte) (Dockerfile, error) {
	switch {
	case len(data) > MaxDockerfileBytes:
		return Dockerfile{}, dockerfileErrorf(0, "the Dockerfile is larger than %d KB", MaxDockerfileBytes>>10)
	case !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0:
		return Dockerfile{}, dockerfileErrorf(0, "the Dockerfile is not text")
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	// Line ends other parsers count differently (a carriage return not
	// right before a line feed, \r\r\n among them, vertical tab, form
	// feed) could hide a line from this check: they are refused.
	if i := strings.IndexAny(text, "\r\v\f"); i >= 0 {
		return Dockerfile{}, dockerfileErrorf(strings.Count(text[:i], "\n")+1, "the Dockerfile has a carriage return, vertical tab or form feed that is not part of a line end")
	}
	lines := strings.Split(text, "\n")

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
			return Dockerfile{}, dockerfileErrorf(i+1, "the parser directive %q is not supported; remove it", m[1])
		}
	}

	logical, err := joinLines(lines)
	if err != nil {
		return Dockerfile{}, err
	}
	st := &stages{names: map[string]bool{}}
	for _, l := range logical {
		if err := checkInstruction(l.text, l.line); err != nil {
			return Dockerfile{}, err
		}
		if err := st.add(l.text, l.line); err != nil {
			return Dockerfile{}, err
		}
	}
	// The backstop: every physical line is also checked as if it began an
	// instruction, and every word of every physical and joined line.
	for i, raw := range lines {
		if err := checkInstruction(raw, i+1); err != nil {
			return Dockerfile{}, err
		}
		if err := st.checkRefs(raw, i+1); err != nil {
			return Dockerfile{}, err
		}
		if err := st.checkWords(raw, i+1); err != nil {
			return Dockerfile{}, err
		}
	}
	for _, l := range logical {
		if err := st.checkWords(l.text, l.line); err != nil {
			return Dockerfile{}, err
		}
	}
	if st.count == 0 {
		return Dockerfile{}, dockerfileErrorf(0, "the Dockerfile has no FROM")
	}
	return Dockerfile{Bases: st.bases}, nil
}

var (
	directiveRe    = regexp.MustCompile(`^#[ \t]*([a-z0-9_-]+)[ \t]*=`)
	continuationRe = regexp.MustCompile(`\\[ \t]*$`)
	commentRe      = regexp.MustCompile(`^#.*$`)
	heredocRe      = regexp.MustCompile(`^[0-9]*<<-?`)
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
	case "run", "copy", "add":
		// Heredocs: a terminator ending in a backslash would hide the next
		// line from this check, and Podman 4.3 has none anyway.
		for _, w := range strings.Fields(rest) {
			if heredocRe.MatchString(strings.Trim(w, `"'[`)) {
				return dockerfileErrorf(line, "heredocs (<<) are not supported in builds on this server")
			}
		}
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
func (s *stages) checkWords(text string, line int) error {
	// Quotes and escapes are removed, not split on: --"net"work=host is
	// --network=host to the runtime's parser.
	clean := strings.NewReplacer(`"`, "", `'`, "", `\`, "", "`", "").Replace(text)
	for _, w := range strings.Fields(clean) {
		low := strings.ToLower(w)
		for _, part := range strings.Split(low, "=") {
			if before, _, ok := strings.Cut(part, ":"); ok && transports[before] && before != "docker" {
				return dockerfileErrorf(line, "%s: names a file or store on the server, which builds may not use", before)
			}
		}
		if _, ok := strings.CutPrefix(low, "--from="); ok {
			if err := s.fromValue(w[len("--from="):], line); err != nil {
				return err
			}
		}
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

// stages follows the stages of a Dockerfile and the images it builds on.
type stages struct {
	names map[string]bool // stage names, lower case
	count int
	bases []string
}

// transports are the names before ":" the container runtime reads as a
// place on the server instead of a registry.
var transports = map[string]bool{
	"docker": true, "docker-archive": true, "docker-daemon": true, "oci": true, "oci-archive": true,
	"dir": true, "containers-storage": true, "ostree": true, "sif": true, "tarball": true,
}

var (
	refDomain = `(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*(?::[0-9]{1,5})?)`
	refPath   = `[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*`
	refRe     = regexp.MustCompile(`^(?:` + refDomain + `/)?` + refPath + `(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[0-9a-f]{64})?$`)
)

// checkImageRef allows a reference to an image in a registry on the
// Internet: no transport, no variable, not this server.
func checkImageRef(ref string, line int, what string) error {
	switch {
	case strings.ContainsAny(ref, "$"):
		return dockerfileErrorf(line, "%s must name the image itself, without a variable", what)
	case !refRe.MatchString(ref):
		return dockerfileErrorf(line, "%s must name an image in a registry (such as node:24-slim or ghcr.io/acme/base:1)", what)
	}
	before, _, _ := strings.Cut(ref, ":")
	if transports[before] {
		return dockerfileErrorf(line, "%s must name an image in a registry, not a file or store on the server", what)
	}
	if first, _, ok := strings.Cut(ref, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		host, _, _ := strings.Cut(first, ":")
		if host == "localhost" || net.ParseIP(host) != nil {
			return dockerfileErrorf(line, "%s must name an image in a registry on the Internet", what)
		}
	}
	return nil
}

func (s *stages) base(ref string) error {
	if !slices.Contains(s.bases, ref) {
		if len(s.bases) >= MaxBaseImages {
			return dockerfileErrorf(0, "the Dockerfile builds on more than %d images", MaxBaseImages)
		}
		s.bases = append(s.bases, ref)
	}
	return nil
}

// add follows FROM and COPY --from.
func (s *stages) add(text string, line int) error {
	cmd, flags, rest := splitInstruction(text)
	switch cmd {
	case "from":
		for _, f := range flags {
			name, value, _ := strings.Cut(strings.TrimPrefix(f, "--"), "=")
			if !strings.EqualFold(name, "platform") {
				return dockerfileErrorf(line, "FROM --%s is not supported", strings.ToLower(name))
			}
			if strings.Contains(value, "$") {
				return dockerfileErrorf(line, "FROM --platform must be given without a variable")
			}
		}
		words := strings.Fields(rest)
		if len(words) != 1 && !(len(words) == 3 && strings.EqualFold(words[1], "as")) {
			return dockerfileErrorf(line, "FROM must be \"FROM image\" or \"FROM image AS name\"")
		}
		ref := words[0]
		switch {
		case s.names[strings.ToLower(ref)]:
		case ref == "scratch":
		default:
			if err := checkImageRef(ref, line, "FROM"); err != nil {
				return err
			}
			if err := s.base(ref); err != nil {
				return err
			}
		}
		s.count++
		if len(words) == 3 {
			name := strings.ToLower(words[2])
			if strings.Contains(name, "$") || !stageRe.MatchString(name) {
				return dockerfileErrorf(line, "the name of a stage may hold only letters, digits, '.', '_' and '-'")
			}
			s.names[name] = true
		}
	case "copy", "add":
		for _, f := range flags {
			name, value, _ := strings.Cut(strings.TrimPrefix(f, "--"), "=")
			if !strings.EqualFold(name, "from") {
				continue
			}
			if cmd == "add" {
				return dockerfileErrorf(line, "ADD --from is not supported; use COPY --from")
			}
			if n, err := strconv.Atoi(value); err == nil {
				// s.count includes the stage this COPY is in; only plain
				// numbers (no +0, 00).
				if n >= 0 && n < s.count-1 && strconv.Itoa(n) == value {
					continue
				}
				return dockerfileErrorf(line, "COPY --from=%s names no earlier stage", value)
			}
			if s.names[strings.ToLower(value)] {
				continue
			}
			if err := checkImageRef(value, line, "COPY --from"); err != nil {
				return err
			}
			if err := s.base(value); err != nil {
				return err
			}
		}
	}
	return nil
}

// fromValue checks the value of a --from word wherever it is: an earlier
// stage (by name or number) or an image in a registry.
func (s *stages) fromValue(value string, line int) error {
	if n, err := strconv.Atoi(value); err == nil {
		// The file's last stage cannot be copied from, by itself or by an
		// earlier one; and only plain numbers (no +0, 00).
		if n >= 0 && n < s.count-1 && strconv.Itoa(n) == value {
			return nil
		}
		return dockerfileErrorf(line, "--from=%s names no earlier stage", value)
	}
	if s.names[strings.ToLower(value)] {
		return nil
	}
	return checkImageRef(value, line, "--from")
}

// checkRefs checks a physical line as if it began FROM, COPY or ADD,
// against the stages of the whole file.
func (s *stages) checkRefs(text string, line int) error {
	cmd, flags, rest := splitInstruction(text)
	if cmd == "onbuild" {
		cmd, flags, rest = splitInstruction(rest)
	}
	switch cmd {
	case "from":
		words := strings.Fields(rest)
		if len(words) == 0 {
			return nil
		}
		if ref := words[0]; ref != "scratch" && !s.names[strings.ToLower(ref)] {
			return checkImageRef(ref, line, "FROM")
		}
	case "copy", "add":
		for _, f := range flags {
			if name, value, _ := strings.Cut(strings.TrimPrefix(f, "--"), "="); strings.EqualFold(name, "from") {
				if err := s.fromValue(value, line); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

var stageRe = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,127}$`)

// MaxFromBytes bounds a ready-made image's reference (Spec.From).
const MaxFromBytes = 512

// ValidFrom checks a ready-made image (Spec.From) as a FROM line's image
// is checked: a reference to an image in a registry on the Internet,
// "name[:tag][@sha256:<64 hex>]", without a variable, a local transport
// (oci-archive:, containers-storage:, …), localhost or an IP address.
// Short names mean Docker Hub. "scratch" is no image to run.
func ValidFrom(ref string) error {
	switch {
	case ref == "":
		return errors.New("the image is missing")
	case len(ref) > MaxFromBytes:
		return fmt.Errorf("the name of the image is longer than %d characters", MaxFromBytes)
	case ref == "scratch":
		return errors.New("the image must name an image in a registry (such as nginx:1.27 or ghcr.io/acme/app:1)")
	}
	if err := checkImageRef(ref, 0, "the image"); err != nil {
		// The same words, without the Dockerfile.
		return errors.New(err.Error())
	}
	// The worker writes it as a Dockerfile: it must pass that check too.
	if _, err := ParseDockerfile([]byte(FromDockerfile(ref))); err != nil {
		return errors.New("the image must name an image in a registry (such as nginx:1.27 or ghcr.io/acme/app:1)")
	}
	return nil
}

// FromDockerfile is the Dockerfile of a build of a ready-made image.
func FromDockerfile(ref string) string { return "FROM " + ref + "\n" }

// PinnedDigest returns the digest a reference pins ("sha256:…"), or "".
func PinnedDigest(ref string) string {
	if _, d, ok := strings.Cut(ref, "@"); ok && ImageIDRe.MatchString(d) {
		return d
	}
	return ""
}
