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
		"FROM node\nRUN echo \\\n\nRUN --network=host true\n":                  "--network",
		"FROM node\nRUN <<EOF\necho hi\nEOF\nRUN --network=host true\n":        "--network",
		"FROM node\nRUN cat <<EOF\nRUN --network=host x\nEOF\n":                "--network", // refused, to stay on the safe side
		"FROM node\nRUN \\\n--network=host true\n":                             "--network",
		"FROM node\nRUN \x00\n":                                                "not text",
		strings.Repeat("#", MaxDockerfileBytes+1):                              "larger",
	}
	for df, want := range bad {
		err := CheckDockerfile([]byte(df))
		if err == nil || !IsDockerfileError(err) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", df, err, want)
		}
	}
}
