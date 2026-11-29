//go:build linux

package worker

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// checkDataMountPoint checks that mount is the app disk (work) mounted
// once more with nosuid, nodev and noexec, as ownpanel-apps-setup does:
// the apps' data is mounted into containers from there.
func checkDataMountPoint(work, mount string) error {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	return checkDataMountInfo(string(data), work, mount)
}

// checkDataMountInfo checks mountinfo: exactly one mount at mount, of the
// whole file system (its root /) of the device mounted at work, with
// nosuid, nodev and noexec.
func checkDataMountInfo(mountinfo, work, mount string) error {
	var workDev, dataDev, dataRoot, dataOpts string
	n := 0
	for _, line := range strings.Split(mountinfo, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 {
			continue
		}
		switch unescapeMountinfo(f[4]) {
		case work:
			workDev = f[2]
		case mount:
			n++
			dataDev, dataRoot, dataOpts = f[2], unescapeMountinfo(f[3]), f[5]
		}
	}
	opts := strings.Split(dataOpts, ",")
	switch {
	case n == 0:
		return fmt.Errorf("%s is not mounted (restart ownpanel-apps-setup)", mount)
	case n > 1:
		return fmt.Errorf("%s is mounted %d times", mount, n)
	case dataDev != workDev || dataRoot != "/":
		return fmt.Errorf("%s is not the app disk", mount)
	case !slices.Contains(opts, "noexec") || !slices.Contains(opts, "nosuid") || !slices.Contains(opts, "nodev"):
		return fmt.Errorf("%s is mounted with %s instead of nosuid,nodev,noexec", mount, dataOpts)
	}
	return nil
}
