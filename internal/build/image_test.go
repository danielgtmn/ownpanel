package build

import (
	"strings"
	"testing"
)

func TestCheckDockerfile(t *testing.T) {
	ok := []string{
		"FROM node:24-slim\nRUN npm ci\nCOPY --from=build --chown=node:node /app /app\nADD https://example.com/acme.tar.gz /x\n",
		"FROM node\nRUN --mount=type=secret,id=TOKEN cat /run/secrets/TOKEN\n",
		"# syntax=docker/dockerfile:1\nFROM node\nRUN echo --network=host\n",
		"FROM node\nRUN echo a \\\n  --network host\n", // an argument of echo
		"# escape=`\nFROM node\nRUN echo a `\n  b\n",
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
		"FROM node\nRUN echo \\\n\nRUN --network=host true\n":             "--network",
		"FROM node\nRUN <<EOF\necho hi\nEOF\nRUN --network=host true\n":   "--network",
		"FROM node\nRUN cat <<EOF\nRUN --network=host x\nEOF\n":           "--network", // refused, to stay on the safe side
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
