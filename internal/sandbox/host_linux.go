//go:build linux

package sandbox

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// QuotaDisk is a disk set up by root for one service (e.g.
// deploy/ownpanel-build-setup): an ext4 file system of its own, mounted
// with nosuid, nodev and project quotas. The service may give its own
// folders a project (the kernel lets the owner do that from outside a
// container); only root can set the quota of a project, and nothing inside
// a container can change the project of a file.
type QuotaDisk struct {
	// Name is how messages call the disk, e.g. "build disk".
	Name string
}

const ext4Magic = 0xEF53

// fsxattr is struct fsxattr of <linux/fs.h>.
type fsxattr struct {
	xflags     uint32
	extsize    uint32
	nextents   uint32
	projid     uint32
	cowextsize uint32
	pad        [8]byte
}

const (
	fsIOCGetXattr      = 0x801c581f // _IOR('X', 31, struct fsxattr)
	fsIOCSetXattr      = 0x401c5820 // _IOW('X', 32, struct fsxattr)
	fsXflagProjInherit = 0x00000200
)

func xattrIoctl(dir string, req uintptr, x *fsxattr) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, uintptr(unsafe.Pointer(x))); errno != 0 {
		return &os.PathError{Op: "ioctl", Path: dir, Err: errno}
	}
	return nil
}

// Check returns nil when dir is the disk: its own ext4 file system,
// mounted without set-user-ID programs and devices, with project quotas.
func (d QuotaDisk) Check(dir string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return err
	}
	if st.Type != ext4Magic {
		return fmt.Errorf("%s is not the %s (no ext4 file system is mounted there)", dir, d.Name)
	}
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		// id parent major:minor root mountpoint options [optional...] - fstype source superoptions
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 || unescapeMount(fields[4]) != dir {
			continue
		}
		sep := -1
		for i := 6; i < len(fields); i++ {
			if fields[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+3 >= len(fields) {
			continue
		}
		mountOpts := strings.Split(fields[5], ",")
		superOpts := strings.Split(fields[sep+3], ",")
		for _, want := range []string{"nosuid", "nodev"} {
			if !contains(mountOpts, want) {
				return fmt.Errorf("the %s is not mounted with %s", d.Name, want)
			}
		}
		if !contains(superOpts, "prjquota") {
			return fmt.Errorf("the %s is not mounted with project quotas (prjquota)", d.Name)
		}
		return nil
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return fmt.Errorf("%s is not a mount point: the %s is not mounted", dir, d.Name)
}

// unescapeMount undoes the octal escapes of /proc/self/mountinfo.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var v int
			if _, err := fmt.Sscanf(s[i+1:i+4], "%03o", &v); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// SetProject gives the empty folder dir the project id; everything created
// below it inherits the project.
func (QuotaDisk) SetProject(dir string, id uint32) error {
	var x fsxattr
	if err := xattrIoctl(dir, fsIOCGetXattr, &x); err != nil {
		return err
	}
	x.projid = id
	x.xflags |= fsXflagProjInherit
	return xattrIoctl(dir, fsIOCSetXattr, &x)
}

// Project returns the project of dir (0 when it has none to hand down).
func (QuotaDisk) Project(dir string) (uint32, error) {
	var x fsxattr
	if err := xattrIoctl(dir, fsIOCGetXattr, &x); err != nil {
		return 0, err
	}
	if x.xflags&fsXflagProjInherit == 0 {
		return 0, nil
	}
	return x.projid, nil
}

// Usage returns the space and the files of the project of dir: for a
// folder with a project, ext4 reports the project's quota and use as the
// size of the file system.
func (QuotaDisk) Usage(dir string) (Usage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return Usage{}, err
	}
	bs := int64(st.Bsize)
	return Usage{
		TotalBytes: int64(st.Blocks) * bs,
		FreeBytes:  int64(st.Bavail) * bs,
		Files:      int64(st.Files),
		FreeFiles:  int64(st.Ffree),
	}, nil
}

// Refused tells whether root's packet filter for this process's user is in
// place. It cannot read the filter (that needs root), so it tries it: the
// filter applies to this user too and answers a datagram to loopback with
// "administratively prohibited", which reaches the socket as EHOSTUNREACH.
// Without the filter the kernel answers "port unreachable" (ECONNREFUSED),
// or nothing.
func Refused() (bool, error) {
	c, err := net.Dial("udp4", "127.0.0.1:9")
	if err != nil {
		return false, fmt.Errorf("testing the packet filter: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	if _, err := c.Write([]byte{0}); err != nil && errors.Is(err, syscall.EHOSTUNREACH) {
		return true, nil
	}
	_, err = c.Read(make([]byte, 1))
	return errors.Is(err, syscall.EHOSTUNREACH), nil
}

// MemTotal is the memory of the machine, or 0.
func MemTotal() int64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "MemTotal:"); ok {
			kb, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
			if err == nil {
				return kb << 10
			}
		}
	}
	return 0
}

const cgroupRoot = "/sys/fs/cgroup"

// Cgroups is the control group systemd delegated to a service
// (Delegate=yes), taken over by DelegateCgroups.
type Cgroups struct {
	// Base is the unit's group in /sys/fs/cgroup; Sub the group below it
	// in which containers run, Parent the same as Podman's --cgroup-parent.
	Base, Sub, Parent string
}

// DelegateCgroups takes over the control group systemd delegated to the
// service: the process moves itself into a leaf "worker", and containers
// run below sub, with the processor, memory and process controllers
// enabled, so their limits are enforced by the kernel. service names the
// service in messages. Call it before Podman starts a process of its own
// (its namespace keeper), which would land in the unit's group, which must
// hold no processes for its controllers to be handed down.
func DelegateCgroups(service, sub string) (*Cgroups, error) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return nil, err
	}
	path := ""
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if v, ok := strings.CutPrefix(line, "0::"); ok {
			path = v
		}
	}
	if path == "" {
		return nil, errors.New("control groups version 2 are not in use")
	}
	path = strings.TrimSuffix(path, "/worker")
	base := filepath.Join(cgroupRoot, path)
	var st syscall.Stat_t
	if err := syscall.Stat(base, &st); err != nil {
		return nil, err
	}
	if st.Uid != uint32(os.Getuid()) {
		return nil, fmt.Errorf("the control group %s is not delegated to the %s (Delegate=yes)", path, service)
	}
	controllers, err := os.ReadFile(filepath.Join(base, "cgroup.controllers"))
	if err != nil {
		return nil, err
	}
	for _, c := range []string{"cpu", "memory", "pids"} {
		if !contains(strings.Fields(string(controllers)), c) {
			return nil, fmt.Errorf("the %s controller is not available to the %s", c, service)
		}
	}
	leaf := filepath.Join(base, "worker")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(leaf, "cgroup.procs"), []byte(strconv.Itoa(os.Getpid())), 0); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(base, "cgroup.subtree_control"), []byte("+cpu +memory +pids"), 0); err != nil {
		return nil, err
	}
	below := filepath.Join(base, sub)
	if err := os.MkdirAll(below, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(below, "cgroup.subtree_control"), []byte("+cpu +memory +pids"), 0); err != nil {
		return nil, err
	}
	return &Cgroups{Base: base, Sub: sub, Parent: path + "/" + sub}, nil
}

// Kill kills every process in the control groups below Sub whose path
// contains match ("" for all) and removes the groups. The kernel does this
// at once for a whole group (cgroup.kill), so nothing escapes by forking.
func (c *Cgroups) Kill(match string) {
	if c == nil || c.Base == "" {
		return
	}
	root := filepath.Join(c.Base, c.Sub)
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() || path == root {
			return nil
		}
		if match == "" || strings.Contains(path, match) {
			dirs = append(dirs, path)
		}
		return nil
	})
	for _, d := range dirs {
		_ = os.WriteFile(filepath.Join(d, "cgroup.kill"), []byte("1"), 0)
	}
	// Deepest first; a group is only removed once it is empty.
	for i := len(dirs) - 1; i >= 0; i-- {
		for try := 0; try < 50; try++ {
			if err := os.Remove(dirs[i]); err == nil || errors.Is(err, os.ErrNotExist) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

// KillTree kills every process in the control group Sub/name and the
// groups below it at once, and removes them. name is one path element. It
// fails when the group is still there after a few seconds: a process of it
// did not end.
func (c *Cgroups) KillTree(name string) error {
	if c == nil || c.Base == "" || name == "" || strings.ContainsAny(name, "/\x00") || name == "." || name == ".." {
		return errors.New("not a control group of the service")
	}
	root := filepath.Join(c.Base, c.Sub, name)
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	})
	if len(dirs) == 0 {
		return nil
	}
	_ = os.WriteFile(filepath.Join(root, "cgroup.kill"), []byte("1"), 0)
	for i := len(dirs) - 1; i >= 0; i-- {
		for try := 0; try < 50; try++ {
			if err := os.Remove(dirs[i]); err == nil || errors.Is(err, os.ErrNotExist) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if _, err := os.Lstat(root); err == nil {
		return fmt.Errorf("processes of %s are still running after they were killed", name)
	}
	return nil
}

// Groups lists the control groups right below Sub (one per version).
func (c *Cgroups) Groups() []string {
	if c == nil || c.Base == "" {
		return nil
	}
	entries, _ := os.ReadDir(filepath.Join(c.Base, c.Sub))
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

// OOMKills is the number of processes the kernel's OOM killer killed in
// the control group Sub/name and below it (memory.events is hierarchical),
// or 0.
func (c *Cgroups) OOMKills(name string) int {
	if c == nil || c.Base == "" || name == "" || strings.ContainsAny(name, "/\x00") || name == "." || name == ".." {
		return 0
	}
	data, err := os.ReadFile(filepath.Join(c.Base, c.Sub, name, "memory.events"))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "oom_kill "); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(v))
			return n
		}
	}
	return 0
}

// Populated lists the control groups below Sub whose path contains match
// and that still hold processes.
func (c *Cgroups) Populated(match string) []string {
	if c == nil || c.Base == "" {
		return nil
	}
	root := filepath.Join(c.Base, c.Sub)
	var out []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() || path == root || (match != "" && !strings.Contains(path, match)) {
			return nil
		}
		if data, err := os.ReadFile(filepath.Join(path, "cgroup.events")); err == nil && strings.Contains(string(data), "populated 1") {
			out = append(out, path)
		}
		return nil
	})
	return out
}
