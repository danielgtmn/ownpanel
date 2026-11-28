package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Restoring one mailbox from a backup (#164). The panel checks who may
// (whoever may import into the mailbox); a restore only adds messages in a
// new folder, nothing is overwritten or deleted, so agents may start one.

type mailboxBackupInfo struct {
	Target     string `json:"target" jsonschema:"id of the backup target; pass it to restore_mailbox"`
	TargetName string `json:"target_name" jsonschema:"name of the backup target"`
	Snapshot   string `json:"snapshot" jsonschema:"id of the backup; pass it to restore_mailbox"`
	Time       string `json:"time" jsonschema:"when the backup was made, RFC 3339 (UTC)"`
}

type mailboxBackupsOutput struct {
	Backups     []mailboxBackupInfo     `json:"backups" jsonschema:"backups the mailbox can be restored from, newest first"`
	Unavailable []mailboxBackupFailInfo `json:"unavailable" jsonschema:"backup targets whose backups could not be listed"`
}

type mailboxBackupFailInfo struct {
	TargetName string `json:"target_name"`
	Error      string `json:"error"`
}

type restoreMailboxInput struct {
	ID       string `json:"id" jsonschema:"mailbox id from list_mailboxes"`
	Target   string `json:"target" jsonschema:"backup target id from list_mailbox_backups"`
	Snapshot string `json:"snapshot" jsonschema:"backup id from list_mailbox_backups"`
	Folder   string `json:"folder,omitempty" jsonschema:"name of the new folder the mail goes into (no slash); default \"Restored <today's date>\""`
}

type mailRestoreInfo struct {
	Address      string `json:"address" jsonschema:"the mailbox"`
	State        string `json:"state" jsonschema:"fetching (mail is fetched from the backup), handover (handed to the mail server), importing (put into the mailbox), done, failed or cancelled"`
	TargetName   string `json:"target_name" jsonschema:"backup target"`
	Snapshot     string `json:"snapshot" jsonschema:"backup id"`
	SnapshotTime string `json:"snapshot_time" jsonschema:"when the backup was made, RFC 3339 (UTC)"`
	Folder       string `json:"folder" jsonschema:"the new folder; the backup's folders are below it"`
	Fetched      int    `json:"fetched" jsonschema:"messages fetched from the backup so far"`
	Messages     int    `json:"messages" jsonschema:"messages to restore, once known"`
	Copied       int    `json:"copied" jsonschema:"messages put into the mailbox"`
	Skipped      int    `json:"skipped" jsonschema:"messages already in the folder from an earlier restore"`
	Failed       int    `json:"failed" jsonschema:"messages that could not be restored"`
	LeftOut      int    `json:"left_out" jsonschema:"messages of the backup left out (marked as deleted, or too large)"`
	Renamed      int    `json:"renamed,omitempty" jsonschema:"folders that got another name below the new folder, as theirs was taken or too long"`
	Error        string `json:"error,omitempty" jsonschema:"why it failed"`
	StartedAt    string `json:"started_at" jsonschema:"RFC 3339 (UTC)"`
	FinishedAt   string `json:"finished_at,omitempty" jsonschema:"RFC 3339 (UTC)"`
}

func mailRestoreInfoOf(r panel.MailRestore) mailRestoreInfo {
	v := mailRestoreInfo{Address: r.Address, State: r.State, TargetName: r.TargetName, Snapshot: r.Snapshot,
		SnapshotTime: backupTime(r.SnapshotTime), Folder: r.Folder, Fetched: r.Fetched, Messages: r.Messages,
		Copied: r.Copied, Skipped: r.Skipped, Failed: r.Failed, LeftOut: r.LeftOut, Renamed: r.Renamed, Error: r.Error, StartedAt: backupTime(r.StartedAt)}
	if r.FinishedAt != nil {
		v.FinishedAt = backupTime(*r.FinishedAt)
	}
	return v
}

type mailRestoreOutput struct {
	Restore *mailRestoreInfo `json:"restore" jsonschema:"the restore under way or the last one; null if there was none since the panel started"`
}

func addMailRestoreTools(s *sdk.Server, p *panel.Service) {
	add(s, &sdk.Tool{
		Name:  "list_mailbox_backups",
		Title: "List the backups of a mailbox",
		Description: "List the backups a mailbox's mail can be restored from (backups with mail made after the mailbox " +
			"was created), newest first. Reading the backup targets may take a while.",
		Annotations: annotations("List the backups of a mailbox", true, false, true),
	}, func(ctx context.Context, c call, in mailboxIDInput) (mailboxBackupsOutput, error) {
		list, err := p.MailboxBackupList(ctx, c.actor, in.ID)
		if err != nil {
			return mailboxBackupsOutput{}, err
		}
		out := mailboxBackupsOutput{Backups: []mailboxBackupInfo{}, Unavailable: []mailboxBackupFailInfo{}}
		for _, b := range list.Backups {
			out.Backups = append(out.Backups, mailboxBackupInfo{Target: b.Target, TargetName: b.TargetName, Snapshot: b.Snapshot, Time: backupTime(b.Time)})
		}
		for _, u := range list.Unavailable {
			out.Unavailable = append(out.Unavailable, mailboxBackupFailInfo{TargetName: u.TargetName, Error: u.Error})
		}
		return out, nil
	})

	add(s, &sdk.Tool{
		Name:  "restore_mailbox",
		Title: "Restore a mailbox from a backup",
		Description: "Put the mail a mailbox had in a backup back into it, in a new folder (\"Restored <date>\" unless " +
			"folder is given) with the backup's folders below it, flags and dates kept. Nothing in the mailbox is " +
			"overwritten or deleted. It runs in the background: follow it with get_mailbox_restore. One restore per " +
			"mailbox at a time. Only call it when the user asked for it.",
		Annotations: annotations("Restore a mailbox from a backup", false, false, false),
	}, func(ctx context.Context, c call, in restoreMailboxInput) (mailRestoreOutput, error) {
		r, err := p.RestoreMailbox(ctx, c.actor, in.ID, panel.MailRestoreInput{Target: in.Target, Snapshot: in.Snapshot, Folder: in.Folder})
		if err != nil {
			return mailRestoreOutput{}, err
		}
		v := mailRestoreInfoOf(r)
		return mailRestoreOutput{Restore: &v}, nil
	})

	add(s, &sdk.Tool{
		Name:        "get_mailbox_restore",
		Title:       "Show a mailbox's restore",
		Description: "Show how the restore of a mailbox from a backup is going, or how the last one ended.",
		Annotations: annotations("Show a mailbox's restore", true, false, true),
	}, func(ctx context.Context, c call, in mailboxIDInput) (mailRestoreOutput, error) {
		r, err := p.MailRestoreOf(ctx, c.actor, in.ID)
		if err != nil || r == nil {
			return mailRestoreOutput{}, err
		}
		v := mailRestoreInfoOf(*r)
		return mailRestoreOutput{Restore: &v}, nil
	})
}
