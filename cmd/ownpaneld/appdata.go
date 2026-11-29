package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
	appworker "github.com/danielgtmn/ownpanel/internal/apps/worker"
	"golang.org/x/sys/unix"
)

// runAppData is `ownpaneld app-data prepare|pack|unpack|swap|drop|repair`: the work on
// an app's data folder (#147), run by the app runtime inside the app
// user's namespace (podman unshare, see internal/apps/worker/agent_data.go)
// where it is root over the ids of the apps and nothing else. Never run it
// as root on the server: everything in the folder is the app's.
//
//	prepare  give the new folder -dir and its files/ to the app's root
//	pack     write files/ of -dir as the app's data stream to stdout
//	unpack   read the app's data stream from stdin into -dir/restore
//	swap     make -dir/restore the new files/, the old one old-<time>
//	drop     remove the old-* folders swaps left (never restore/)
//	repair   put -dir in order after a restore or swap was cut off
//
// A failure ends with one line on stderr (the runtime passes it on).
func runAppData(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ownpaneld app-data prepare|pack|unpack|swap|drop|repair -dir DIR -app APP -id-base N")
	}
	op := args[0]
	fs := flag.NewFlagSet(appworker.AppDataCommand, flag.ContinueOnError)
	dir := fs.String("dir", "", "the app's data folder (data/<app> on the app disk)")
	app := fs.String("app", "", "the app")
	base := fs.Int("id-base", 0, "the id of the app's root in this namespace")
	key := fs.String("key", "", "pack: the key of the data, written into the stream")
	maxBytes := fs.Int64("max-bytes", 0, "pack: the most bytes of files to copy (0: no bound)")
	maxEntries := fs.Int("max-entries", 0, "pack: the most entries to copy (0: the format's most)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	err := appData(op, *dir, *app, *base, appdata.PackOptions{Key: *key, MaxBytes: *maxBytes, MaxEntries: *maxEntries})
	if err != nil {
		fmt.Fprintln(os.Stderr, strings.ReplaceAll(err.Error(), "\n", " "))
		os.Exit(1)
	}
	return nil
}

func appData(op, dir, app string, base int, o appdata.PackOptions) error {
	switch {
	case !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || filepath.Base(dir) != app || !apps.ValidApp(app):
		return errors.New("not the data folder of an app")
	case base < 1 || base > appworker.MaxApps*appworker.IDsPerApp:
		return errors.New("not the ids of an app")
	case os.Geteuid() != 0:
		// Inside the namespace the app user is root; outside it would
		// lack the rights (and must never have them as the real root).
		return errors.New("app-data runs inside the app user's namespace (podman unshare)")
	}
	switch op {
	case "prepare":
		return appdata.Prepare(dir, base)
	case "pack":
		w := bufio.NewWriterSize(os.Stdout, 256<<10)
		if err := appdata.Pack(w, filepath.Join(dir, "files"), app, base, o); err != nil {
			return err
		}
		return w.Flush()
	case "unpack":
		// Only restore/: the data an earlier swap replaced may still be
		// going (drop) at the same time.
		if err := appdata.RemoveRestore(dir); err != nil {
			return fmt.Errorf("removing what an earlier restore left: %v", err)
		}
		_, err := appdata.Unpack(bufio.NewReaderSize(os.Stdin, 256<<10), filepath.Join(dir, "restore"), app, base, true)
		if err != nil {
			_ = appdata.RemoveRestore(dir)
		}
		return err
	case "swap":
		return appdata.Swap(dir)
	case "drop":
		return appdata.Drop(dir)
	case "repair":
		return appdata.Repair(dir, base)
	}
	return fmt.Errorf("unknown operation %q", op)
}

// runAppsDataQuotas is `ownpaneld apps-data-quotas`, run as root by
// ownpanel-apps-setup: it reads the limits the app service asks for
// (state/data-quotas on the app disk, a file of the app user's) and prints
// the lines setquota -b takes for the projects of the apps' data, for
// every slot. The file is opened below the app disk without following a
// link, must be a small regular file of the owner of the disk, and every
// number is checked: no slot beyond -max-apps, no limit below the least,
// all limits together within -data-size. Otherwise it fails and the
// limits stay as they are. Slots without data get the least possible.
func runAppsDataQuotas(args []string) error {
	fs := flag.NewFlagSet("apps-data-quotas", flag.ExitOnError)
	work := fs.String("work", "/var/lib/ownpanel-apps/work", "the app disk")
	maxApps := fs.Int("max-apps", 20, "OWNPANEL_APPS_MAX")
	dataSize := fs.String("data-size", "", "OWNPANEL_APPS_DATA_SIZE")
	fs.Parse(args)
	room, err := parseSize(*dataSize)
	if err != nil {
		return fmt.Errorf("-data-size: %w", err)
	}
	if *maxApps < 1 || *maxApps > appworker.MaxApps {
		return errors.New("-max-apps is out of range")
	}
	data, err := readAppsQuotaFile(*work)
	if err != nil {
		return err
	}
	limits, err := parseDataQuotas(data, *maxApps, room)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(os.Stdout)
	for slot := range *maxApps {
		kb, files := int64(64), int64(16)
		if l, ok := limits[slot]; ok {
			kb, files = l/1024, apps.DataFilesLimit(l)
		}
		fmt.Fprintf(w, "%d 0 %d 0 %d\n", appworker.ProjectDataBase+slot, kb, files)
	}
	return w.Flush()
}

// parseDataQuotas checks the limits file: "<slot> <bytes>" per line.
func parseDataQuotas(data []byte, maxApps int, room int64) (map[int]int64, error) {
	out := map[int]int64{}
	var total int64
	for n, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if line == "" && n == 0 {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 {
			return nil, fmt.Errorf("line %d of the limits is not valid", n+1)
		}
		slot, err1 := strconv.Atoi(f[0])
		limit, err2 := strconv.ParseInt(f[1], 10, 64)
		if err1 != nil || err2 != nil || slot < 0 || slot >= maxApps || limit < apps.MinDataBytes || limit > room {
			return nil, fmt.Errorf("line %d of the limits is not valid", n+1)
		}
		if _, dup := out[slot]; dup {
			return nil, fmt.Errorf("line %d of the limits names a slot twice", n+1)
		}
		total += limit
		if total > room {
			return nil, errors.New("the limits of the apps' data add up to more than OWNPANEL_APPS_DATA_SIZE")
		}
		out[slot] = limit
	}
	return out, nil
}

// readAppsQuotaFile reads state/data-quotas below work as root without
// trusting anything the app user controls: no link is followed, the file
// must be regular, belong to the owner of work and be small. A missing
// file is empty.
func readAppsQuotaFile(work string) ([]byte, error) {
	f, err := openBelow(work, "state", "data-quotas")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

// openBelow opens the regular file dir/sub/name without following a
// link in sub or name, and checks it belongs to the owner of dir and is
// at most 64 KB.
func openBelow(dir, sub, name string) (*os.File, error) {
	top, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	defer unix.Close(top)
	var owner unix.Stat_t
	if err := unix.Fstat(top, &owner); err != nil {
		return nil, err
	}
	mid, err := unix.Openat(top, sub, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: filepath.Join(dir, sub), Err: err}
	}
	defer unix.Close(mid)
	fd, err := unix.Openat(mid, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: filepath.Join(dir, sub, name), Err: err}
	}
	f := os.NewFile(uintptr(fd), filepath.Join(dir, sub, name))
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		f.Close()
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != owner.Uid || st.Size > 64<<10 {
		f.Close()
		return nil, fmt.Errorf("%s is not a small file of the app user", f.Name())
	}
	return f, nil
}
