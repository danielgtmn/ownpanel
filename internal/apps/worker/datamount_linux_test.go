//go:build linux

package worker

import "testing"

// The adoption check accepts exactly the app's own data folder at /data,
// from the app disk, with nosuid, nodev and noexec.
func TestCheckMountinfo(t *testing.T) {
	good := "4756 4761 7:1 /data/acme/files /data rw,nosuid,nodev,noexec,noatime - ext4 /dev/loop1 rw,prjquota\n" +
		"4000 4761 0:50 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw\n"
	if err := checkMountinfo(good, "7:1", "/data/acme/files"); err != nil {
		t.Fatal(err)
	}
	for name, info := range map[string]string{
		"no noexec":     "1 2 7:1 /data/acme/files /data rw,nosuid,nodev,noatime - ext4 /dev/loop1 rw\n",
		"another app":   "1 2 7:1 /data/other/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
		"another disk":  "1 2 8:1 /data/acme/files /data rw,nosuid,nodev,noexec - ext4 /dev/sda1 rw\n",
		"read-only":     "1 2 7:1 /data/acme/files /data ro,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
		"nothing":       "",
		"one below":     "1 2 7:1 /data/acme/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n3 1 0:9 / /data/x rw,nosuid,nodev,noexec - tmpfs t rw\n",
		"twice":         "1 2 7:1 /data/acme/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n3 1 7:1 /data/acme/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
		"escaped other": "1 2 7:1 /data/acme\\040x/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
	} {
		if err := checkMountinfo(info, "7:1", "/data/acme/files"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDataMountOK(t *testing.T) {
	m := []inspectedMount{{Type: "bind", Source: "/m/data/a/files", Destination: "/data", RW: true, Options: []string{"nosuid", "nodev", "noexec", "rbind"}}}
	b := []string{"/m/data/a/files:/data:rw,nosuid,nodev,noexec,rprivate"}
	if !dataMountOK(m, b, "/m/data/a/files") {
		t.Fatal("refused")
	}
	if dataMountOK(m, b, "/m/data/b/files") || dataMountOK(append(m, m[0]), b, "/m/data/a/files") || dataMountOK(nil, nil, "/m/data/a/files") ||
		dataMountOK(m, []string{"/m/data/a/files:/data:ro,nosuid,nodev,noexec"}, "/m/data/a/files") {
		t.Error("accepted")
	}
}

// The mount the data comes from is the whole app disk, once, without
// programs.
func TestCheckDataMountInfo(t *testing.T) {
	work := "1 2 7:1 / /w rw,nosuid,nodev - ext4 /dev/loop1 rw,prjquota\n"
	good := work + "3 2 7:1 / /m rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw,prjquota\n"
	if err := checkDataMountInfo(good, "/w", "/m"); err != nil {
		t.Fatal(err)
	}
	for name, info := range map[string]string{
		"missing":   work,
		"exec":      work + "3 2 7:1 / /m rw,nosuid,nodev - ext4 /dev/loop1 rw\n",
		"subfolder": work + "3 2 7:1 /data /m rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
		"other dev": work + "3 2 8:1 / /m rw,nosuid,nodev,noexec - ext4 /dev/sda1 rw\n",
		"twice":     good + "4 3 0:9 / /m rw,nosuid,nodev - tmpfs t rw\n",
	} {
		if err := checkDataMountInfo(info, "/w", "/m"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
