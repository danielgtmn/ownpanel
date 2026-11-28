package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSeccompProfile(t *testing.T) {
	dir := t.TempDir()
	def := filepath.Join(dir, "seccomp.json")
	os.WriteFile(def, []byte(`{"defaultAction":"SCMP_ACT_ERRNO","defaultErrnoRet":1,"archMap":[{"architecture":"SCMP_ARCH_X86_64"}],
	 "syscalls":[
	  {"names":["read","unshare","clone","write","io_uring_setup","io_uring_enter","io_uring_register","keyctl"],"action":"SCMP_ACT_ALLOW","args":[],"comment":""},
	  {"names":["add_key","request_key"],"action":"SCMP_ACT_ALLOW"},
	  {"names":["clone3"],"action":"SCMP_ACT_ALLOW"},
	  {"names":["setns","mount"],"action":"SCMP_ACT_ALLOW","includes":{"caps":["CAP_SYS_ADMIN"]}}]}`), 0o644)
	data, err := SeccompProfile([]string{filepath.Join(dir, "missing.json"), def})
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		DefaultAction string            `json:"defaultAction"`
		ArchMap       []json.RawMessage `json:"archMap"`
		Syscalls      []struct {
			Names    []string `json:"names"`
			Action   string   `json:"action"`
			ErrnoRet int      `json:"errnoRet"`
			Args     []struct {
				Index    int    `json:"index"`
				Value    uint64 `json:"value"`
				ValueTwo uint64 `json:"valueTwo"`
				Op       string `json:"op"`
			} `json:"args"`
		} `json:"syscalls"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	if p.DefaultAction != "SCMP_ACT_ERRNO" || len(p.ArchMap) != 1 {
		t.Errorf("the rest of the default changed: %s", data)
	}
	seen := map[string][]string{}
	for _, r := range p.Syscalls {
		for _, n := range r.Names {
			seen[n] = append(seen[n], r.Action)
		}
		if slices.Contains(r.Names, "clone") {
			if len(r.Args) != 1 || r.Args[0].Value != 0x7E020000 || r.Args[0].ValueTwo != 0 || r.Args[0].Op != "SCMP_CMP_MASKED_EQ" || r.Args[0].Index != 0 {
				t.Errorf("clone rule: %+v", r)
			}
		}
		if slices.Contains(r.Names, "clone3") && (r.Action != "SCMP_ACT_ERRNO" || r.ErrnoRet != 38) {
			t.Errorf("clone3 rule: %+v", r)
		}
		if slices.Contains(r.Names, "unshare") && (r.Action != "SCMP_ACT_ERRNO" || r.ErrnoRet != 1 || !slices.Contains(r.Names, "setns")) {
			t.Errorf("unshare rule: %+v", r)
		}
		if slices.Contains(r.Names, "io_uring_setup") && (r.Action != "SCMP_ACT_ERRNO" || r.ErrnoRet != 38 || !slices.Contains(r.Names, "io_uring_enter") || !slices.Contains(r.Names, "io_uring_register")) {
			t.Errorf("io_uring rule: %+v", r)
		}
		if slices.Contains(r.Names, "keyctl") && (r.Action != "SCMP_ACT_ERRNO" || r.ErrnoRet != 1 || !slices.Contains(r.Names, "add_key") || !slices.Contains(r.Names, "request_key")) {
			t.Errorf("key ring rule: %+v", r)
		}
	}
	for _, n := range []string{"unshare", "setns", "clone", "clone3", "io_uring_setup", "io_uring_enter", "io_uring_register", "add_key", "keyctl", "request_key"} {
		if len(seen[n]) != 1 {
			t.Errorf("%s has %d rules: %v", n, len(seen[n]), seen[n])
		}
	}
	if !slices.Equal(seen["read"], []string{"SCMP_ACT_ALLOW"}) || !slices.Equal(seen["mount"], []string{"SCMP_ACT_ALLOW"}) {
		t.Errorf("other system calls changed: %v", seen)
	}
	// No default, or one that allows everything: refused.
	if _, err := SeccompProfile([]string{filepath.Join(dir, "missing.json")}); err == nil {
		t.Error("no default filter was accepted")
	}
	os.WriteFile(def, []byte(`{"defaultAction":"SCMP_ACT_ALLOW","syscalls":[{"names":["read"],"action":"SCMP_ACT_ALLOW"}]}`), 0o644)
	if _, err := SeccompProfile([]string{def}); err == nil {
		t.Error("a filter that allows everything was accepted")
	}
}
