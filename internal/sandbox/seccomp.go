package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// The system call filter of builds and apps. Podman's default filter lets
// a process create new namespaces (unshare, clone with CLONE_NEW*), so
// code in a container could make a user namespace of its own and, as root
// there, reach kernel interfaces that are otherwise closed to it, such as
// nf_tables or mounting file systems: the main way out of containers in
// recent years. Neither builds nor apps need that. The filter is Podman's
// default (the one installed with Podman, so it follows the distribution)
// with these changes, as Docker's default filter has for processes without
// CAP_SYS_ADMIN:
//
//   - unshare and setns are refused (EPERM);
//   - clone is allowed only without any CLONE_NEW* flag;
//   - clone3 answers ENOSYS, so the C library falls back to clone (its
//     flags are in memory, where a filter cannot look).

// SeccompDefaults are where Podman's default filter is installed.
var SeccompDefaults = []string{"/usr/share/containers/seccomp.json", "/etc/containers/seccomp.json"}

// cloneNewFlags is CLONE_NEWNS|NEWCGROUP|NEWUTS|NEWIPC|NEWUSER|NEWPID|NEWNET.
const cloneNewFlags = 0x7E020000

const (
	errnoEPERM  = 1
	errnoENOSYS = 38
)

// SeccompProfile returns the filter, made from the first of defaults that
// exists.
func SeccompProfile(defaults []string) ([]byte, error) {
	var raw []byte
	var err error
	for _, p := range defaults {
		if raw, err = os.ReadFile(p); err == nil {
			break
		}
	}
	if raw == nil {
		return nil, fmt.Errorf("Podman's default system call filter is missing (%v)", defaults)
	}
	var profile map[string]json.RawMessage
	if err := json.Unmarshal(raw, &profile); err != nil {
		return nil, fmt.Errorf("Podman's default system call filter is not readable: %v", err)
	}
	var syscalls []map[string]json.RawMessage
	if err := json.Unmarshal(profile["syscalls"], &syscalls); err != nil || len(syscalls) == 0 {
		return nil, errors.New("Podman's default system call filter has no list of system calls")
	}
	var defaultAction string
	if err := json.Unmarshal(profile["defaultAction"], &defaultAction); err != nil || defaultAction == "SCMP_ACT_ALLOW" {
		return nil, errors.New("Podman's default system call filter allows what it does not name")
	}
	ours := []string{"unshare", "setns", "clone", "clone3"}
	var out []map[string]json.RawMessage
	for _, rule := range syscalls {
		var names []string
		if err := json.Unmarshal(rule["names"], &names); err != nil {
			return nil, errors.New("Podman's default system call filter has a rule without names")
		}
		names = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(ours, n) })
		if len(names) == 0 {
			continue
		}
		rule["names"], _ = json.Marshal(names)
		out = append(out, rule)
	}
	add := func(rule map[string]any) {
		r := map[string]json.RawMessage{}
		for k, v := range rule {
			r[k], _ = json.Marshal(v)
		}
		out = append(out, r)
	}
	add(map[string]any{"names": []string{"unshare", "setns"}, "action": "SCMP_ACT_ERRNO", "errnoRet": errnoEPERM,
		"comment": "ownpanel: no new namespaces"})
	add(map[string]any{"names": []string{"clone"}, "action": "SCMP_ACT_ALLOW",
		"args":    []map[string]any{{"index": 0, "value": cloneNewFlags, "valueTwo": 0, "op": "SCMP_CMP_MASKED_EQ"}},
		"comment": "ownpanel: clone without CLONE_NEW* flags"})
	add(map[string]any{"names": []string{"clone3"}, "action": "SCMP_ACT_ERRNO", "errnoRet": errnoENOSYS,
		"comment": "ownpanel: clone3 cannot be filtered; the C library falls back to clone"})
	profile["syscalls"], _ = json.Marshal(out)
	return json.MarshalIndent(profile, "", "\t")
}

// WriteSeccompProfile writes the filter to path (0600).
func WriteSeccompProfile(path string, defaults []string) error {
	data, err := SeccompProfile(defaults)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}
