package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
	"github.com/danielgtmn/ownpanel/internal/backup"
	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/backup/worker"
	"github.com/danielgtmn/ownpanel/internal/panel"
)

// The data of apps in backups (#147). It comes from the app service, which
// reads each app's folder as the app user (never as root); everything in
// the stream is checked (appdata.Check) before it goes into a backup.
// Backup targets keep it as the part backup.AppDataDir, backed up with
// the sites; a whole-server restore leaves it out (the apps need their
// app service first), and the data of one app is restored from the panel
// or with `ownpaneld restore-app-data`.

// appDataSource returns where the backup gets the apps' data: the app
// service at socket. nil (and no error) when the app service is not set up
// on this server; an error when it is but does not answer.
func appDataSource(socket string) (*backup.AppDataSource, error) {
	if _, err := os.Stat(appsStateFile); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	fi, err := os.Stat(socket)
	if err != nil || fi.Mode()&fs.ModeSocket == 0 {
		if !appsReady(appsStateFile) {
			// Apps are turned off or unavailable here: no data.
			return nil, nil
		}
		return nil, fmt.Errorf("the app service does not run (%s), so the data of the apps cannot be backed up; start it (systemctl start ownpanel-apps) or leave the data out", socket)
	}
	c := apps.NewClient(socket)
	return &backup.AppDataSource{
		Apps: func(ctx context.Context) ([]string, error) {
			list, err := c.DataList(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]string, 0, len(list))
			for _, d := range list {
				// A database's files are backed up as its dump
				// (backupdatabases.go), never copied while it runs.
				if d.Engine == "" {
					out = append(out, d.App)
				}
			}
			return out, nil
		},
		Write: func(ctx context.Context, app string, w io.Writer) error {
			ctx, cancel := context.WithTimeout(ctx, apps.DataStreamTimeout)
			defer cancel()
			return c.DataArchive(ctx, app, w)
		},
	}, nil
}

// appsStateFile is where install.sh says whether apps are set up.
var appsStateFile = apps.StateFile

// appsReady tells whether the state file says apps are set up here
// ("state=ready"; a file that cannot be read counts as set up, so the
// data is not left out unnoticed).
func appsReady(file string) bool {
	data, err := os.ReadFile(file)
	if err != nil {
		return true
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "state="); ok {
			return v == "ready"
		}
	}
	return true
}

// appDataPart is the part backup.AppDataDir of a backup to a target.
func appDataPart(ctx context.Context, src *backup.AppDataSource, except []string) sourcePart {
	return sourcePart{name: backup.AppDataDir, write: func(w io.Writer) error {
		tw := tar.NewWriter(w)
		st, err := backup.WriteAppData(ctx, tw, *src, true, except)
		if err != nil {
			return err
		}
		reportAppData(st)
		return tw.Close()
	}}
}

func reportAppData(st backup.AppDataStats) {
	if len(st.Failed) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: the data of %d apps could not be backed up (%s): %v\n", len(st.Failed), strings.Join(st.Failed, ", "), st.FailedErr)
	}
	if len(st.Warned) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: the data of %d apps is backed up whole, but copying it ended with an error (%s): %v\n", len(st.Warned), strings.Join(st.Warned, ", "), st.WarnedErr)
	}
}

// runRestoreAppData is `ownpaneld restore-app-data`: the data of one app
// from an archive of `ownpaneld backup`, put in place by the app service
// (the app's versions stop for a moment and start again).
func runRestoreAppData(args []string) error {
	fl := flag.NewFlagSet("restore-app-data", flag.ExitOnError)
	archive := fl.String("archive", "", "an archive written by ownpaneld backup (.tar.gz)")
	app := fl.String("app", "", "the app (its site's name) whose data is replaced")
	from := fl.String("from", "", "the app whose data in the archive is taken (default: -app)")
	socket := fl.String("app-service", apps.DefaultSocket, "socket of the app service")
	fl.Parse(args)
	if *from == "" {
		*from = *app
	}
	if *archive == "" || !apps.ValidApp(*app) || !apps.ValidApp(*from) {
		return errors.New("restore-app-data needs -archive <file> and -app <site>")
	}
	f, err := os.Open(*archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%s is not an archive of ownpaneld backup: %v", *archive, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	start := time.Now()
	c := apps.NewClient(*socket)
	// The key of the app's data before (a root tool: it restores data of
	// any site, but says when it is an earlier one's).
	before, _ := c.Data(ctx, *app)
	st, d, err := restoreAppDataFrom(ctx, c, gz, *from, *app)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Restored the data of %s: %d files, %s (%s of %s used) in %s.\n",
		*app, st.Files, size(st.Bytes), size(d.UsedBytes), size(d.LimitBytes), time.Since(start).Round(time.Second))
	if w := keyWarning(*from, *app, st.Key, before.Key); w != "" {
		fmt.Fprintln(os.Stderr, w)
	}
	return nil
}

// keyWarning says when restored data names another key than the app's
// data had: it belongs to an earlier site of the name (or, with -from, to
// another app, which is what was asked for).
func keyWarning(from, to, archiveKey, appKey string) string {
	if from != to || archiveKey == "" || appKey == "" || archiveKey == appKey {
		return ""
	}
	return fmt.Sprintf("Warning: the data in the archive belongs to an earlier site named %s, not to the site that has the name now.", to)
}

// restoreAppDataFrom finds the data of from in the tar stream r (an
// archive of ownpaneld backup) and has the app service put it in place as
// to's data.
func restoreAppDataFrom(ctx context.Context, c *apps.Client, r io.Reader, from, to string) (appdata.Stats, apps.Data, error) {
	tr := tar.NewReader(r)
	top := appdata.Top(from) + "/"
	var first *tar.Header
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return appdata.Stats{}, apps.Data{}, fmt.Errorf("the archive holds no data of the app %s", from)
		}
		if err != nil {
			return appdata.Stats{}, apps.Data{}, fmt.Errorf("the archive is not readable: %v", err)
		}
		if hdr.Name == top {
			first = hdr
			break
		}
	}
	pr, pw := io.Pipe()
	var st appdata.Stats
	done := make(chan struct{})
	go func() {
		defer close(done)
		tw := tar.NewWriter(pw)
		// Check stops after the owners file of the app.
		var err error
		st, err = appdata.CheckTar(tr, first, tw, appdata.CheckOptions{From: from, To: to})
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	d, err := c.RestoreData(ctx, to, pr)
	pr.CloseWithError(errors.New("stopped"))
	<-done
	return st, d, err
}

// ---- backup targets: the panel lists and restores one app's data ----

// appDataRow is one backup that holds an app's data.
type appDataRow struct {
	Snapshot     string    `json:"snapshot"`
	SnapshotTime time.Time `json:"snapshot_time"`
	Files        int64     `json:"files"`
	Bytes        int64     `json:"bytes"`
	// Key is the key the data names ("" for none).
	Key string `json:"key,omitempty"`
}

// appDataBackups lists the backups that hold the data of app; with only
// set, just that backup is read (a restore checks the one it was asked
// for, without reading through all of them).
func appDataBackups(ctx context.Context, r *backuprepo.Repo, app, only string) ([]appDataRow, int, error) {
	rows := []appDataRow{}
	if !apps.ValidApp(app) {
		return rows, 0, errors.New("not a valid app")
	}
	var ids []string
	if only != "" {
		ids = []string{only}
	} else {
		infos, err := r.Snapshots(ctx)
		if err != nil {
			return rows, 0, err
		}
		for _, info := range infos {
			ids = append(ids, info.ID)
		}
	}
	top, owners := appdata.Top(app), apps.DataOwnersName(app)
	unread := 0
	for _, id := range ids {
		s, err := r.Snapshot(ctx, id)
		if only != "" && errors.Is(err, backuprepo.ErrSnapshotNotFound) {
			return rows, 0, nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return rows, unread, ctx.Err()
			}
			unread++
			continue
		}
		var row *appDataRow
		for e, err := range s.Entries(ctx) {
			if err != nil {
				if ctx.Err() != nil {
					return rows, unread, ctx.Err()
				}
				unread++
				row = nil
				break
			}
			if e.Path == top {
				row = &appDataRow{Snapshot: id, SnapshotTime: s.Time}
				continue
			}
			if row == nil {
				continue
			}
			if e.Path == owners {
				// The data is complete.
				rows = append(rows, *row)
				break
			}
			if k, ok := strings.CutPrefix(e.Path, top+"/key-"); ok && apps.ValidDataKey(k) {
				row.Key = k
				continue
			}
			if !strings.HasPrefix(e.Path, top+"/files/") {
				continue
			}
			if e.Mode.IsRegular() {
				row.Files++
				row.Bytes += e.Size
			}
		}
	}
	return rows, unread, nil
}

// restoreAppData writes the data of an app in a backup to restoreFD as
// its data stream.
func restoreAppData(ctx context.Context, r *backuprepo.Repo, req targetRequest) error {
	if !apps.ValidApp(req.Site) {
		return errors.New("not a valid app")
	}
	out := os.NewFile(restoreFD, "restore")
	if out == nil {
		return errors.New("no place to write the restored data to")
	}
	defer out.Close()
	if fi, err := out.Stat(); err != nil || fi.Mode()&fs.ModeNamedPipe == 0 {
		return errors.New("no place to write the restored data to")
	}
	top, owners := appdata.Top(req.Site), apps.DataOwnersName(req.Site)
	_, err := r.RestoreTar(ctx, req.Snapshot, out, backuprepo.RestoreOptions{Filter: func(p string) bool {
		return p == top || strings.HasPrefix(p, top+"/") || p == owners
	}})
	if errors.Is(err, backuprepo.ErrNothingSelected) {
		return &worker.TargetError{Code: worker.CodeNotFound, Msg: "the data of this app is not in the backup"}
	}
	if err != nil {
		return err
	}
	return out.Close()
}

// childTargets' side (panel.BackupAppData).
var _ panel.BackupAppData = childTargets{}

func (childTargets) AppDataBackups(ctx context.Context, c target.Config, key, app, backup string) (panel.BackupAppDataScan, error) {
	resp, err := runTargetChild(ctx, targetRequest{Op: "app-data-backups", Target: c, Key: key, Site: app, Snapshot: backup}, nil)
	if err != nil {
		return panel.BackupAppDataScan{}, err
	}
	out := panel.BackupAppDataScan{Unread: max(resp.SiteVersionsUnread, 0)}
	for _, row := range resp.AppData {
		out.Backups = append(out.Backups, panel.BackupAppDataRow{Snapshot: clean(row.Snapshot), SnapshotTime: row.SnapshotTime,
			Files: row.Files, Bytes: row.Bytes, Key: row.Key})
	}
	return out, nil
}

func (childTargets) RestoreAppData(ctx context.Context, c target.Config, key, snapshot, app string, w io.Writer) error {
	_, err := runTargetChildOut(ctx, targetRequest{Op: "restore-app-data", Target: c, Key: key, Snapshot: snapshot, Site: app}, nil, w)
	if err != nil {
		return fmt.Errorf("restore the data: %w", err)
	}
	return nil
}
