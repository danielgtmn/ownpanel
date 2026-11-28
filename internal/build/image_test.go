package build

import (
	"strings"
	"testing"
)

func TestCheckDockerfile(t *testing.T) {
	ok := []string{
		"FROM node:24-slim\nRUN npm ci\nCOPY --from=build --chown=node:node /app /app\nADD https://example.com/acme.tar.gz /x\n",
		"FROM node\nRUN --mount=type=secret,id=TOKEN cat /run/secrets/TOKEN\n",
		"# a comment\nFROM node\nRUN echo a \\\n  # inside\n  b\n",
		"FROM node\nRUN --mount=type=secret,id=T,uid=1000,gid=1000,mode=0400,required=true cat /run/secrets/T\n",
		"\xef\xbb\xbfFROM node\nRUN true\n",
		"FROM node\r\nRUN true\r\n",
		"FROM node\r\nRUN true\r\n",
		"FROM node\nONBUILD RUN npm ci\n",
	}
	for _, df := range ok {
		if err := CheckDockerfile([]byte(df)); err != nil {
			t.Errorf("refused %q: %v", df, err)
		}
	}
	bad := map[string]string{
		"FROM node\nRUN --network=host curl x\n":                          "--network",
		"FROM node\nrun --network=none true\n":                            "--network",
		"FROM node\nRUN --security=insecure true\n":                       "--security",
		"FROM node\nRUN --device=/dev/kvm true\n":                         "--device",
		"FROM node\nRUN --mount=type=bind,source=/,target=/h ls\n":        "type=bind",
		"FROM node\nRUN --mount=source=/,target=/h ls\n":                  "type=bind",
		"FROM node\nRUN --mount=type=cache,target=/c ls\n":                "type=cache",
		"FROM node\nRUN --mount=type=secret,id=a,src=/etc/passwd ls\n":    "src",
		"FROM node\nRUN --mount=type=ssh ls\n":                            "type=ssh",
		"FROM node\nONBUILD RUN --mount=type=cache,target=/c ls\n":        "type=cache",
		"FROM node\nADD git@example.com:acme/app.git /app\n":              "Git",
		"FROM node\nADD https://example.com/acme/app.git /app\n":          "Git",
		"FROM node\nADD --keep-git-dir=true https://example.com/x /app\n": "keep-git-dir",
		"# directive=x\nFROM node\n":                                      "directive",
		"# escape=x\nFROM node\n":                                         "escape",
		"# syntax=docker/dockerfile:1\nFROM node\n":                       "syntax",
		"\n  # Syntax = x\nFROM node\n":                                   "syntax",
		// What Buildah reads and a simpler parser would not (the review of
		// #176): empty and comment lines inside a continuation, a
		// byte-order mark before a directive, continued words, quoted and
		// escaped flags, and flags that are arguments.
		"FROM node\nRUN \\\n\n--network=host true\n":                           "--network",
		"FROM node\nRUN \\\n# x\n--mount=type=bind,source=/,target=/h ls /h\n": "type=bind",
		"\xef\xbb\xbf# escape=`\nFROM node\nRUN `\n--network=host true\n":      "escape",
		"FROM node\nRUN --net\\\nwork=host true\n":                             "--network",
		"FROM node\nRUN \"--network=host\" true\n":                             "--network",
		"FROM node\nRUN --net\\work=host true\n":                               "--network",
		"FROM node\nRUN '--mount=type=cache,target=/c' ls\n":                   "type=cache",
		"FROM node\nRUN echo a \\\n  --network host\n":                         "--network",
		"FROM node\nRUN --mount type=bind,source=/,target=/h ls\n":             "--mount",
		"FROM node\nRUN --NETWORK=host true\n":                                 "--network",
		"FROM node\nRUN cat <<-EOF\nhi\nEOF\n":                                 "heredoc",
		"FROM node\nRUN cat 3<<EOF\nhi\nEOF\n":                                 "heredoc",
		"FROM node\nCOPY <<EOF /x\nhi\nEOF\n":                                  "heredoc",
		"FROM node\nONBUILD RUN <<EOF\nhi\nEOF\n":                              "heredoc",
		// A terminator ending in a backslash hid the next line (review 2).
		"FROM node\nRUN <<EOF\\\nx\nEOF\\\nCOPY --from=oci-archive:x / /\n": "heredoc",
		// Words anywhere (review 2): quotes inside a flag, transports and
		// --from on lines that begin no instruction here.
		"FROM node\nRUN --\"net\"work=host true\n":         "--network",
		"FROM node\nRUN echo \\\n  oci-archive:/x\n":       "oci-archive",
		"FROM node\nLABEL a=\"containers-storage:[x]y\"\n": "containers-storage",
		"FROM node\nRUN true \\\nFROM dir:/x\n":            "registry", //            "dir",
		"FROM node\nRUN echo \\\n--from=oci-archive:x\n":   "file or store",
		"FROM node\nRUN echo --from=$X\n":                  "variable",
		"FROM node\nRUN echo \\\nCOPY --from=9 / /\n":      "--from=9",
		// The second review: line ends that hide the next line.
		"FROM node\r\r\nCOPY --from=oci-archive:x / /\r\n":                "carriage return",
		"FROM oci-archive:x\r\r\n":                                        "carriage return",
		"FROM node\nRUN true \\\r\r\nADD https://github.com/a/b.git /x\n": "carriage return",
		"FROM node\nRUN a\rb\n":                                           "carriage return",
		"FROM node\r\r\r\nRUN true\n":                                     "carriage return",
		"FROM node\nRUN true \v\\\nx\n":                                   "vertical tab",
		"FROM node\nRUN true \f\\\nx\n":                                   "form feed",
		"FROM node\nRUN echo \\\n\nRUN --network=host true\n":             "--network",
		"FROM node\nRUN <<EOF\necho hi\nEOF\nRUN --network=host true\n":   "heredoc",
		"FROM node\nRUN cat <<EOF\nRUN --network=host x\nEOF\n":           "heredoc",
		"FROM node\nRUN \\\n--network=host true\n":                        "--network",
		"FROM node\nRUN \x00\n":                                           "not text",
		strings.Repeat("#", MaxDockerfileBytes+1):                         "larger",
	}
	for df, want := range bad {
		err := CheckDockerfile([]byte(df))
		if err == nil || !IsDockerfileError(err) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", df, err, want)
		}
	}
}

func TestDockerfileImages(t *testing.T) {
	df, err := ParseDockerfile([]byte("FROM node:24-slim AS build\nRUN npm ci\nFROM ghcr.io/acme/base:1@sha256:" + strings.Repeat("a", 64) + "\nCOPY --from=build /app /app\nCOPY --from=0 /x /x\nCOPY --from=docker.io/library/busybox:1 /bin/busybox /bin/\nFROM build\nFROM scratch\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"node:24-slim", "ghcr.io/acme/base:1@sha256:" + strings.Repeat("a", 64), "docker.io/library/busybox:1"}
	if strings.Join(df.Bases, " ") != strings.Join(want, " ") {
		t.Errorf("bases %v", df.Bases)
	}
	// Places on the server instead of a registry, and variables that could
	// name them (the review of #176).
	for _, bad := range []string{
		"FROM oci-archive:/var/lib/ownpanel-build/work/results/1.image.tar\n",
		"FROM docker-archive:/tmp/x.tar\n",
		"FROM dir:/var/lib/ownpanel-build/work\n",
		"FROM oci:123/abc\n",
		"FROM containers-storage:[overlay@/var/lib/ownpanel-build/work/slots/1/store/storage]sha256:abc\n",
		"FROM docker-daemon:x\n",
		"FROM docker://node:24\n",
		"ARG B=oci-archive:/x\nFROM $B\n",
		"ARG B=x\nFROM ${B}\n",
		"FROM localhost/acme:1\n",
		"FROM 127.0.0.1:5000/acme\n",
		"FROM 10.0.0.1/acme\n",
		"FROM node\nCOPY --from=oci-archive:/x.tar / /\n",
		"FROM node\nCOPY --from=$X / /\n",
		"FROM node\nCOPY --from=5 / /\n",
		"FROM node\nCOPY --from=0 / /\n",             // its own stage (review 2)
		"FROM node\nFROM node\nCOPY --from=+0 / /\n", // only plain numbers (final review)
		"FROM node\nFROM node\nCOPY --from=00 / /\n",
		"FROM node\nFROM node\nRUN echo \\\nCOPY --from=1 / /\n", // the last stage, on a continuation line
		"FROM\u00a0oci-archive:x\n",                              // not an instruction to Buildah either: no FROM
		"FROM node\nRUN true\r",                                  // a carriage return without a line end
		"FROM node\nFROM node\nCOPY --from=1 / /\n",
		"FROM node\nADD --from=node / /\n",
		"FROM --platform=$BUILDPLATFORM node\n",
		"FROM node AS a b\n",
		"RUN true\n",
	} {
		if _, err := ParseDockerfile([]byte(bad)); !IsDockerfileError(err) {
			t.Errorf("accepted %q: %v", bad, err)
		}
	}
}
