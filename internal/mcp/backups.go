package mcp

import (
	"context"
	"fmt"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Backups (#162): agents can see the state of backups, list the backups on
// a target and start one. Targets, credentials, schedules and the recovery
// key are managed by people in the panel; nothing here hands out a secret.
// Whoever may publish a version of a site may also get an old version of
// it back from a backup (#165), as a new version that is not live.

type backupRunInfo struct {
	ID         string `json:"id" jsonschema:"id of the run"`
	Trigger    string `json:"trigger" jsonschema:"schedule or manual (asked for with run_backup_now or in the panel)"`
	Status     string `json:"status" jsonschema:"succeeded or failed"`
	StartedAt  string `json:"started_at" jsonschema:"RFC 3339 (UTC)"`
	FinishedAt string `json:"finished_at" jsonschema:"RFC 3339 (UTC)"`
	SnapshotID string `json:"snapshot_id,omitempty" jsonschema:"id of the backup it made"`
	Files      int64  `json:"files" jsonschema:"files in the backup"`
	Bytes      int64  `json:"bytes" jsonschema:"size of all files in the backup"`
	NewBytes   int64  `json:"new_bytes" jsonschema:"bytes that were not on the target yet"`
	Uploaded   int64  `json:"uploaded" jsonschema:"bytes sent to the target (compressed, encrypted)"`
	Pruned     int    `json:"pruned" jsonschema:"old backups removed by the retention rule afterwards"`
	Error      string `json:"error,omitempty" jsonschema:"why it failed, or a problem after a backup that worked"`
	Skipped    int64  `json:"skipped,omitempty" jsonschema:"files left out because they could not be read (the rest is saved)"`
	// SkippedFirst names the first few left-out files, with the reason.
	SkippedFirst []string         `json:"skipped_first,omitempty" jsonschema:"the first few left-out files: path (reason)"`
	Parts        []backupPartInfo `json:"parts" jsonschema:"size of each part it backed up (empty for a failed run)"`
	// ExcludedSites and ExcludedMailboxes were left out by choice.
	ExcludedSites     int `json:"excluded_sites" jsonschema:"sites left out of this backup because they are set to be left out of backups"`
	ExcludedMailboxes int `json:"excluded_mailboxes" jsonschema:"mailboxes left out of this backup because they are set to be left out of backups"`
}

type backupPartInfo struct {
	Name     string `json:"name" jsonschema:"panel (database and key), sites, mail or certificates"`
	Files    int64  `json:"files"`
	Bytes    int64  `json:"bytes" jsonschema:"size of its files"`
	NewBytes int64  `json:"new_bytes" jsonschema:"bytes of it that were not on the target yet"`
}

type backupProgressInfo struct {
	Part      string   `json:"part" jsonschema:"the part being backed up: panel, sites, mail or certificates"`
	Done      []string `json:"done" jsonschema:"the parts backed up already"`
	Files     int64    `json:"files" jsonschema:"files read so far"`
	Bytes     int64    `json:"bytes" jsonschema:"size of the files read so far"`
	NewBytes  int64    `json:"new_bytes" jsonschema:"bytes so far that were not on the target yet"`
	Uploaded  int64    `json:"uploaded" jsonschema:"bytes sent to the target so far"`
	UpdatedAt string   `json:"updated_at" jsonschema:"when this was reported, RFC 3339 (UTC)"`
}

func backupRunInfoOf(r *panel.BackupRun) *backupRunInfo {
	if r == nil {
		return nil
	}
	return &backupRunInfo{ID: r.ID, Trigger: r.Trigger, Status: r.Status, StartedAt: backupTime(r.StartedAt),
		FinishedAt: backupTime(r.FinishedAt), SnapshotID: r.SnapshotID, Files: r.Files, Bytes: r.Bytes,
		NewBytes: r.NewBytes, Uploaded: r.Uploaded, Pruned: r.Pruned, Error: r.Error, Skipped: r.Skipped,
		SkippedFirst: skippedInfo(r.SkippedFirst), Parts: partsInfo(r.Parts),
		ExcludedSites: r.ExcludedSites, ExcludedMailboxes: r.ExcludedMailboxes}
}

func partsInfo(list []panel.BackupRunPart) []backupPartInfo {
	out := []backupPartInfo{}
	for _, p := range list {
		out = append(out, backupPartInfo{Name: p.Name, Files: p.Files, Bytes: p.Bytes, NewBytes: p.NewBytes})
	}
	return out
}

func skippedInfo(list []panel.BackupSkipped) []string {
	var out []string
	for _, f := range list {
		out = append(out, f.Path+" ("+f.Reason+")")
	}
	return out
}

func backupTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

type backupTargetInfo struct {
	ID           string              `json:"id" jsonschema:"target id; pass it to list_backup_snapshots or run_backup_now"`
	Name         string              `json:"name" jsonschema:"name given in the panel"`
	Type         string              `json:"type" jsonschema:"s3 or sftp"`
	Description  string              `json:"description" jsonschema:"where the backups go, without credentials"`
	Times        []string            `json:"times" jsonschema:"daily times of scheduled backups (server time); empty: only when asked"`
	Retention    string              `json:"retention" jsonschema:"which backups are kept"`
	Parts        []string            `json:"parts" jsonschema:"what is backed up: panel (database and key, always), sites, mail, certificates"`
	NextRun      string              `json:"next_run,omitempty" jsonschema:"next scheduled backup, RFC 3339 (UTC)"`
	LastRun      *backupRunInfo      `json:"last_run,omitempty" jsonschema:"the newest run"`
	LastSuccess  *backupRunInfo      `json:"last_success,omitempty" jsonschema:"the newest run that worked"`
	Overdue      bool                `json:"overdue" jsonschema:"no backup worked for longer than the alert days set in the panel"`
	Running      bool                `json:"running" jsonschema:"a backup to this target runs now"`
	Requested    bool                `json:"requested" jsonschema:"a backup was asked for and waits to start"`
	RequestStuck bool                `json:"request_stuck" jsonschema:"the backup asked for has waited more than 15 minutes while no backup ran: the server's backup service does not take it up; asking again replaces it"`
	Progress     *backupProgressInfo `json:"progress,omitempty" jsonschema:"how far the backup that runs now is (missing right after it started)"`
	// ExpectedFiles is set while a backup runs.
	ExpectedFiles *int64 `json:"expected_files,omitempty" jsonschema:"while a backup runs: files of the last backup that worked, to compare with progress.files"`
}

type backupStatusOutput struct {
	Scheduled bool               `json:"scheduled" jsonschema:"whether this server runs scheduled backups (false: not installed with the installer)"`
	Targets   []backupTargetInfo `json:"targets"`
}

func backupTargetInfoOf(t panel.BackupTarget) backupTargetInfo {
	v := backupTargetInfo{ID: t.ID, Name: t.Name, Type: t.Type, Description: t.Description, Times: t.Schedule.Times,
		Retention: retentionText(t.Retention), LastRun: backupRunInfoOf(t.LastRun), LastSuccess: backupRunInfoOf(t.LastSuccess),
		Overdue: t.Overdue, Running: t.Running != nil, Requested: t.Requested, RequestStuck: t.RequestStuck, Parts: t.Parts}
	if t.NextRun != nil {
		v.NextRun = backupTime(*t.NextRun)
	}
	if r := t.Running; r != nil {
		v.ExpectedFiles = r.ExpectedFiles
		if p := r.Progress; p != nil {
			v.Progress = &backupProgressInfo{Part: p.Part, Done: p.Done, Files: p.Files, Bytes: p.Bytes, NewBytes: p.NewBytes,
				Uploaded: p.Uploaded, UpdatedAt: backupTime(p.UpdatedAt)}
			if v.Progress.Done == nil {
				v.Progress.Done = []string{}
			}
		}
	}
	return v
}

func retentionText(r panel.BackupRetention) string {
	return fmt.Sprintf("newest %d, %d daily, %d weekly, %d monthly", r.Last, r.Daily, r.Weekly, r.Monthly)
}

type backupTargetIDInput struct {
	Target string `json:"target" jsonschema:"id of the backup target, from backup_status"`
}

type backupSnapshotInfo struct {
	ID    string   `json:"id" jsonschema:"id of the backup"`
	Time  string   `json:"time" jsonschema:"when it was made, RFC 3339 (UTC)"`
	Host  string   `json:"host" jsonschema:"server it was made on"`
	Parts []string `json:"parts" jsonschema:"what it holds: the database, secret.key, sites, caddy, mail-tls, mail"`
	Files int64    `json:"files"`
	Bytes int64    `json:"bytes" jsonschema:"size of all files"`
	Error string   `json:"error,omitempty" jsonschema:"set when its list of files could not be read"`
}

type backupSnapshotsOutput struct {
	Snapshots []backupSnapshotInfo `json:"snapshots" jsonschema:"newest first"`
}

type siteBackupVersionInfo struct {
	Version     string `json:"version" jsonschema:"id the version had on the server; pass it to restore_site_version_from_backup"`
	PublishedAt string `json:"published_at,omitempty" jsonschema:"when it was published, RFC 3339 (UTC)"`
	Target      string `json:"target" jsonschema:"id of the backup target that holds it"`
	TargetName  string `json:"target_name" jsonschema:"name of that target"`
	Backup      string `json:"backup" jsonschema:"id of the newest backup that holds it"`
	BackupTime  string `json:"backup_time" jsonschema:"when that backup was made, RFC 3339 (UTC)"`
	Files       int64  `json:"files"`
	Bytes       int64  `json:"bytes" jsonschema:"size of its files"`
}

type siteBackupProblemInfo struct {
	Target     string `json:"target"`
	TargetName string `json:"target_name"`
	Error      string `json:"error" jsonschema:"why its backups could not be looked at"`
}

type siteBackupVersionsOutput struct {
	Versions []siteBackupVersionInfo `json:"versions" jsonschema:"versions in backups that are not on the server, newest first"`
	Problems []siteBackupProblemInfo `json:"problems" jsonschema:"backup targets that could not be read; the list may lack their versions"`
	Excluded bool                    `json:"excluded" jsonschema:"the site is left out of backups, so backups made since hold none of its versions"`
}

type restoreSiteVersionInput struct {
	Site    string `json:"site" jsonschema:"site name"`
	Target  string `json:"target" jsonschema:"id of the backup target, from list_site_versions_in_backups"`
	Backup  string `json:"backup" jsonschema:"id of the backup, from list_site_versions_in_backups"`
	Version string `json:"version" jsonschema:"id of the version, from list_site_versions_in_backups"`
}

type runBackupOutput struct {
	Target backupTargetInfo `json:"target"`
}

// addBackupTools registers the backup tools.
func addBackupTools(s *sdk.Server, p *panel.Service) {
	add(s, &sdk.Tool{
		Name:  "backup_status",
		Title: "Backup status",
		Description: "Show the backup targets of this server (admins only): where backups go, what they hold, when they run, " +
			"which are kept, the last run (with the size of each part) and the last one that worked, and whether one runs now " +
			"and how far it is. Credentials are never shown.",
		Annotations: annotations("Backup status", true, false, true),
	}, func(ctx context.Context, c call, _ struct{}) (backupStatusOutput, error) {
		st, err := p.BackupStatus(ctx, c.actor)
		if err != nil {
			return backupStatusOutput{}, err
		}
		out := backupStatusOutput{Scheduled: st.Scheduled, Targets: []backupTargetInfo{}}
		for _, t := range st.Targets {
			out.Targets = append(out.Targets, backupTargetInfoOf(t))
		}
		return out, nil
	})

	add(s, &sdk.Tool{
		Name:  "list_backup_snapshots",
		Title: "List backups on a target",
		Description: "List the backups stored on a backup target, newest first (admins only). It connects to the target, " +
			"so it can take a while.",
		Annotations: annotations("List backups on a target", true, false, true),
	}, func(ctx context.Context, c call, in backupTargetIDInput) (backupSnapshotsOutput, error) {
		list, err := p.BackupSnapshots(ctx, c.actor, in.Target)
		if err != nil {
			return backupSnapshotsOutput{}, err
		}
		out := backupSnapshotsOutput{Snapshots: []backupSnapshotInfo{}}
		for _, sn := range list {
			out.Snapshots = append(out.Snapshots, backupSnapshotInfo{ID: sn.ID, Time: backupTime(sn.Time), Host: sn.Host,
				Parts: sn.Parts, Files: sn.Files, Bytes: sn.Bytes, Error: sn.Error})
		}
		return out, nil
	})

	add(s, &sdk.Tool{
		Name:  "run_backup_now",
		Title: "Back up now",
		Description: "Start a backup to a backup target now, of the parts it backs up (admins only). It runs in the background; " +
			"backup_status shows it running and then its result.",
		Annotations: annotations("Back up now", false, false, false),
	}, func(ctx context.Context, c call, in backupTargetIDInput) (runBackupOutput, error) {
		t, err := p.RunBackupNow(ctx, c.actor, in.Target)
		if err != nil {
			return runBackupOutput{}, err
		}
		return runBackupOutput{Target: backupTargetInfoOf(t)}, nil
	})

	add(s, &sdk.Tool{
		Name:  "list_site_versions_in_backups",
		Title: "List versions of a site in backups",
		Description: "List the versions of a site that are in the server's backups but no longer on the server, newest " +
			"first, each with the newest backup that holds it. Needs the right to publish to the site. It connects to " +
			"every backup target and looks through their backups, so it can take a while.",
		Annotations: annotations("List versions of a site in backups", true, false, true),
	}, func(ctx context.Context, c call, in siteInput) (siteBackupVersionsOutput, error) {
		v, err := p.SiteBackupVersions(ctx, c.actor, in.Site)
		if err != nil {
			return siteBackupVersionsOutput{}, err
		}
		out := siteBackupVersionsOutput{Versions: []siteBackupVersionInfo{}, Problems: []siteBackupProblemInfo{}, Excluded: v.Excluded}
		for _, x := range v.Versions {
			info := siteBackupVersionInfo{Version: x.ID, Target: x.Target, TargetName: x.TargetName, Backup: x.Backup,
				BackupTime: backupTime(x.BackupTime), Files: x.Files, Bytes: x.Bytes}
			if x.PublishedAt != nil {
				info.PublishedAt = backupTime(*x.PublishedAt)
			}
			out.Versions = append(out.Versions, info)
		}
		for _, pr := range v.Problems {
			out.Problems = append(out.Problems, siteBackupProblemInfo{Target: pr.Target, TargetName: pr.TargetName, Error: pr.Error})
		}
		return out, nil
	})

	add(s, &sdk.Tool{
		Name:  "restore_site_version_from_backup",
		Title: "Restore a site version from a backup",
		Description: "Get a version of a site back from a backup (see list_site_versions_in_backups). It is added as a new " +
			"version that is not live: check it at its preview_url, then make it live with make_version_live. Nothing " +
			"on the server is overwritten. Needs the right to publish to the site.",
		Annotations: annotations("Restore a site version from a backup", false, false, false),
	}, func(ctx context.Context, c call, in restoreSiteVersionInput) (publishOutput, error) {
		pub, err := p.RestoreSiteVersion(ctx, c.actor, in.Site, panel.RestoreSiteVersionInput{Target: in.Target, Backup: in.Backup, Version: in.Version})
		return publishOutput{Site: siteView(pub.Site), Version: pub.Release, Live: pub.Live, PreviewURL: pub.PreviewURL}, err
	})
}
