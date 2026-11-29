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
	var workDev, dataDev, dataOpts string
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 10 {
			continue
		}
		switch unescapeMountinfo(f[4]) {
		case work:
			workDev = f[2]
		case mount:
			dataDev, dataOpts = f[2], f[5]
		}
	}
	opts := strings.Split(dataOpts, ",")
	switch {
	case dataDev == "":
		return fmt.Errorf("%s is not mounted (restart ownpanel-apps-setup)", mount)
	case dataDev != workDev:
		return fmt.Errorf("%s is not the app disk", mount)
	case !slices.Contains(opts, "noexec") || !slices.Contains(opts, "nosuid") || !slices.Contains(opts, "nodev"):
		return fmt.Errorf("%s is mounted with %s instead of nosuid,nodev,noexec", mount, dataOpts)
	}
	return nil
}
