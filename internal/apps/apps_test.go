package apps

import (
	"fmt"
	"strings"
	"testing"
)

const img = "sha256:abababababababababababababababababababababababababababababababab"

func TestNames(t *testing.T) {
	for s, want := range map[string]bool{"shop": true, "my-shop-2": true, "Shop": false, "-x": false, "a/b": false, "": false} {
		if ValidApp(s) != want {
			t.Errorf("ValidApp(%q) != %v", s, want)
		}
	}
	for s, want := range map[string]bool{"v1": true, "20261128T120000.000Z-abc123": true, "1.2.3": true, "../x": false, "a_b": false, "v1.": false, strings.Repeat("a", 65): false} {
		if ValidVersion(s) != want {
			t.Errorf("ValidVersion(%q) != %v", s, want)
		}
	}
	for s, want := range map[string]bool{img: true, "docker.io/library/node:22": false, "sha256:ABAB": false, strings.TrimPrefix(img, "sha256:"): false} {
		if ValidImage(s) != want {
			t.Errorf("ValidImage(%q) != %v", s, want)
		}
	}
}

func TestSpecValidateNamesNoValues(t *testing.T) {
	secret := "hunter2-secret"
	for _, s := range []Spec{
		{Image: img, Port: 80, Env: map[string]string{"A": secret + "\n"}},
		{Image: img, Port: 80, Secrets: map[string]string{"A": secret + "\x00"}},
		{Image: img, Port: 80, Env: map[string]string{"A": secret}, Secrets: map[string]string{"A": secret}},
		{Image: img, Port: 80, Env: map[string]string{"A": strings.Repeat(secret, 3000)}},
		{Image: img, Port: 80, Env: map[string]string{"A-B": secret}},
		{Image: img, Port: 70000},
		{Image: "node:22", Port: 80},
	} {
		err := s.Validate()
		if err == nil {
			t.Errorf("%v was accepted", s)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("the error repeats a value: %v", err)
		}
	}
	ok := Spec{Image: img, Port: 3000, Env: map[string]string{"NODE_ENV": "production", "PATH": "/x"}, Secrets: map[string]string{"KEY": "v"}}
	if err := ok.Validate(); err != nil {
		t.Error(err)
	}
	if str := fmt.Sprintf("%v %#v %s", ok, ok, ok); strings.Contains(str, "production") || strings.Contains(str, "KEY") {
		t.Errorf("a printed spec shows its variables: %s", str)
	}
}

func TestLimitsResolve(t *testing.T) {
	got, err := Limits{MemoryBytes: 1 << 40}.Resolve(DefaultLimits, MaxLimits)
	if err != nil || got.MemoryBytes != MaxLimits.MemoryBytes || got.CPUMillis != DefaultLimits.CPUMillis {
		t.Errorf("got %+v, %v", got, err)
	}
	for _, l := range []Limits{{CPUMillis: -1}, {MemoryBytes: 1 << 20}, {Processes: 2}, {CPUMillis: 10}, {LogBytes: 100}} {
		if _, err := l.Resolve(DefaultLimits, MaxLimits); err == nil {
			t.Errorf("%+v was accepted", l)
		}
	}
}
