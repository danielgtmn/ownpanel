package store

import (
	"errors"
	"time"

	"github.com/danielgtmn/ablage"
)

// The rows as stored. Field (column) names are those of the tables from
// before ablage, so the one-time conversion (legacy.go) copies column by
// column. Times are whole seconds (see Store.now); a time.Time that is not
// a pointer and is zero means "never".

type userRow struct {
	ID string
	// Name is unique, compared byte by byte.
	Name string `db:",unique"`
	// PasswordHash is only kept for users from before sign-in moved to the
	// auth tables, until they are moved (authmove.go).
	PasswordHash string
	Role         string
	// AuthUserID points at the sign-in user (sesam's auth_users.id); nil
	// until the user was moved. While a panel user points at it, the
	// sign-in user cannot be deleted (restrict): the panel user goes first.
	AuthUserID *string `db:",ref=auth_users,unique"`
	CreatedAt  time.Time
}

// sessionRow is a session from before sign-in moved; only read to move
// unmoved users (authmove.go). id is the hex SHA-256 of the cookie value.
type sessionRow struct {
	ID        string
	UserID    string `db:",ref=users,cascade,index"`
	CreatedAt time.Time
	ExpiresAt time.Time
}

type tokenRow struct {
	ID     string
	UserID string `db:",ref=users,cascade,index"`
	Name   string
	Hash   string `db:",unique"`
	Access string
	// Sites is nil for every site the user may use.
	Sites      *[]string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	ExpiresAt  *time.Time
}

// siteRow: the id is the site name. A user who owns sites cannot be
// deleted (restrict).
type siteRow struct {
	ID        string
	OwnerID   *string `db:",ref=users,index"`
	CreatedAt time.Time
	// BackupExcluded: the site's files are left out of every backup
	// (#179).
	BackupExcluded bool
	// Kind is "" for a site of files, SiteKindApp for an app (#143);
	// changed by MakeAppSite and MakeFilesSite (#216).
	Kind string
}

// siteAppRow holds the settings of a site that runs as an app (#143). #144
// adds what the running app needs.
type siteAppRow struct {
	ID                   string
	SiteName             string `db:",ref=sites,cascade,unique"`
	HealthPath           string
	HealthTimeoutSeconds int
	Preset               string
	// Dockerfile is the path of the Dockerfile the app is built from, ""
	// to look for one (build.CleanDockerfile).
	Dockerfile string
	// Image is the ready-made image the app runs (#238), as the person
	// entered it ("name[:tag][@sha256:…]", build.ValidFrom); "" = the
	// site is built from its source. An app site has either a linked
	// source or an image.
	Image     string
	UpdatedAt time.Time
	// CreatedAt is when the app site was made (#147: data without a key
	// that is older is an earlier site's); zero for sites from before.
	CreatedAt time.Time
	// User is "UID:GID" the app starts as (apps.Spec.User), "" for its
	// image's user; MemoryBytes its memory limit, 0 for the app
	// service's default. Only app templates set them (#243).
	User        string
	MemoryBytes int64
}

// appVersionRow is a version of an app site (#143): the release of
// internal/deploy with the same id holds no files, this row what the app
// service needs. The id is "<site>/<version>".
type appVersionRow struct {
	ID        string
	SiteName  string `db:",ref=sites,cascade,index"`
	Version   string
	Image     string
	Port      int
	Recipe    string
	Upstream  string
	State     string
	Message   string
	ImageGone bool
	CreatedAt time.Time
	UpdatedAt time.Time
	// From and FromDigest: the ready-made image the version was fetched
	// from and the digest the registry gave for it (#238); "" for
	// versions built from a source.
	From       string
	FromDigest string
}

// siteDomainRow: the id is the domain.
type siteDomainRow struct {
	ID       string
	SiteName string `db:",ref=sites,cascade,index"`
}

// activityRow: Seq numbers the entries in the order they were written
// (entries from before ablage keep their former id as Seq).
type activityRow struct {
	ID     string
	Seq    int64 `db:",unique"`
	At     time.Time
	Actor  string
	Action string
	Target string
	Detail string
}

// settingRow: the id is the key.
type settingRow struct {
	ID    string
	Value string
}

type dnsConnectionRow struct {
	ID            string
	UserID        string `db:",ref=users,cascade"`
	Provider      string
	Name          string
	Secret        []byte // sealed by the panel
	CreatedAt     time.Time
	LastCheckedAt *time.Time
	LastError     string
	CanWrite      *bool
	ZoneCount     *int
}

type dnsZoneRow struct {
	ID           string
	ConnectionID string `db:",ref=dns_connections,cascade"`
	Zone         string
	CreatedAt    time.Time
}

type domainRow struct {
	ID        string
	UserID    string `db:",ref=users,cascade"`
	Domain    string
	CreatedAt time.Time
}

// redirectRow: SourcePath "" ⇔ SiteName nil (a domain redirect); checked in
// Go (checkRedirect) instead of a table constraint. A user who owns domain
// redirects cannot be deleted (restrict).
type redirectRow struct {
	ID           string
	OwnerID      *string `db:",ref=users,index"`
	SiteName     *string `db:",ref=sites,cascade,index"`
	SourceDomain string
	SourcePath   string
	Target       string
	Code         int
	KeepPath     bool
	KeepQuery    bool
	CreatedAt    time.Time
}

// The mail tables below (organisations through noForwardingRow) are left
// from versions with e-mail, which moved to OwnMail. Nothing reads or
// writes them any more, except that deleting a user hands their mail
// domains to an admin (handOverMailDomains). They stay declared so the
// data of existing installations stays intact and the one-time conversion
// of old databases (legacy.go) keeps copying it; never remove them.

type organisationRow struct {
	ID        string
	OwnerID   string `db:",ref=users,cascade,index"`
	Name      string
	CreatedAt time.Time
}

// mailDomainRow: the id is the domain. The owner reference restricts
// deleting a user, so DeleteUser hands the domains over first.
type mailDomainRow struct {
	ID             string
	OwnerID        string `db:",ref=users,index"`
	Active         bool
	ActivatedAt    *time.Time
	CheckedAt      *time.Time
	CheckError     string
	CreatedAt      time.Time
	OrganisationID *string `db:",ref=organisations,setnull,index"`
	// NoMCP: no mailbox of the domain may be used from AI programs (G7);
	// false, the default, allows it.
	NoMCP bool `db:"no_mcp"`
}

// dkimKeyRow: ActiveDomain holds the domain while the key is active and is
// nil otherwise; its unique index allows one active key per domain.
type dkimKeyRow struct {
	ID           string
	Domain       string `db:",ref=mail_domains,cascade"`
	Selector     string
	PrivateKey   []byte // sealed by the panel
	PublicKey    string
	State        string
	CreatedAt    time.Time
	ActiveDomain *string `db:",unique"`
}

type mailboxRow struct {
	ID                      string
	StorageID               string `db:",unique"`
	Domain                  string `db:",ref=mail_domains,cascade"`
	LocalPart               string
	PasswordHash            string
	QuotaBytes              int64
	SendPerHour             int
	SendPerDay              int
	CreatedAt               time.Time
	DisplayName             string
	AppPasswordsOnly        bool
	Revision                int64
	AdminPasswordAt         time.Time
	AdminDisplayNameAt      time.Time
	AdminAppPasswordsOnlyAt time.Time
	Kind                    string
	KeepSentCopy            bool
	AdminGrantsAt           time.Time
	// BackupExcluded: the mailbox's mail, calendars and contacts are left
	// out of every backup (#179).
	BackupExcluded bool
	// NoMCP: the mailbox may not be used from AI programs (G7); false, the
	// default, allows it.
	NoMCP bool `db:"no_mcp"`
	// Booking is the booking policy of a room or equipment (G5b-2) as
	// JSON; empty for other kinds.
	Booking string
}

type mailAliasRow struct {
	ID                string
	Domain            string `db:",ref=mail_domains,cascade"`
	LocalPart         string
	Targets           []string
	CreatedAt         time.Time
	SenderPolicy      string
	HideFromDirectory bool
}

// pendingDeleteRow: the id is the storage id.
type pendingDeleteRow struct {
	ID        string
	CreatedAt time.Time
}

type appPasswordRow struct {
	ID          string
	MailboxID   string `db:",ref=mailboxes,cascade,index"`
	Name        string
	MAC         string `db:"mac"`
	CreatedAt   time.Time
	LastUsedAt  *time.Time
	LastUsedNet string
}

// grantRow: MailboxID != GranteeID, checked in Go.
type grantRow struct {
	ID        string
	MailboxID string `db:",ref=mailboxes,cascade"`
	GranteeID string `db:",ref=mailboxes,cascade,index"`
	Rights    string // names separated by spaces
	CreatedAt time.Time
}

type noForwardingRow struct {
	ID        string
	MailboxID string `db:",unique,ref=mailboxes,cascade"`
}

// githubAppRow is a GitHub App the panel created. AppID is GitHub's id of
// the App (external data, unique); the row id is the panel's own.
// OwnerType is "User" or "Organization", checked in Go (checkGitHubApp).
// PrivateKey, WebhookSecret and ClientSecret are sealed by the panel
// (internal/panel/github.go names the purposes); they are never stored in
// the clear and never leave the panel.
type githubAppRow struct {
	ID            string
	AppID         int64 `db:",unique"`
	Slug          string
	Name          string
	ClientID      string
	OwnerLogin    string
	OwnerType     string
	HTMLURL       string `db:"html_url"`
	PrivateKey    []byte
	WebhookSecret []byte
	ClientSecret  []byte
	CreatedBy     *string `db:",ref=users,setnull,index"`
	CreatedAt     time.Time
	LastCheckedAt *time.Time
	LastError     string
}

// githubInstallationRow is an installation as GitHub last reported it
// (GitHub stays the source of truth; a refresh replaces the rows of an
// App). The id is GitHub's installation id in decimal: it is the natural
// key, GitHub's webhooks and the install redirect name it, and it never
// changes. AccountType ("User", "Organization") and RepositorySelection
// ("all", "selected") are checked in Go (checkGitHubInstallation).
// RepositoryCount is nil until the repositories were listed once.
type githubInstallationRow struct {
	ID                  string
	AppID               string `db:",ref=github_apps,cascade,index"`
	AccountLogin        string
	AccountType         string
	RepositorySelection string
	Suspended           bool
	RepositoryCount     *int
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// siteSourceRow is where a site's code comes from: at most one per site
// (unique SiteName), removed with the site. Kind is "github" or "git";
// checkSource stands for the former table constraints.
//
// Kind github: a repository of a GitHub App installation, identified by
// GitHub's numeric RepositoryID (external data, it survives renames);
// Repository holds owner/name for display and is refreshed whenever the
// panel sees the repository. InstallationID becomes nil when the
// installation or its whole connection is removed: the source stays, so
// the site shows "connection missing" with the repository it was linked
// to, until someone links it again or unlinks it.
//
// Kind git: any Git host (#111). Repository holds the checked clone
// address (SSH or HTTPS). For SSH, DeployKey is the sealed private key of
// the site's deploy key and DeployPublicKey its public half (an
// authorized_keys line); HostKey is the SSH server's key the person
// confirmed (authorized_keys format), and HostKeyNew the different key the
// server showed since, until someone accepts it or it shows the confirmed
// one again. NotifySecret is the sealed secret of the notification address
// and NotifyID the random id in that address (unique; nil for GitHub).
// CheckedAt and CheckError are the result of the last time the panel
// reached the repository (empty error: it worked).
type siteSourceRow struct {
	ID             string
	SiteName       string `db:",ref=sites,cascade,unique"`
	Kind           string
	InstallationID *string `db:",ref=github_installations,setnull,index"`
	RepositoryID   *int64  `db:",index"`
	Repository     string
	Branch         string
	PublishOnPush  bool
	DeployKey      []byte
	NotifySecret   []byte
	CreatedBy      *string `db:",ref=users,setnull,index"`
	CreatedAt      time.Time
	UpdatedAt      time.Time
	// Kind git (#111).
	DeployPublicKey string
	HostKey         string
	HostKeyNew      string
	NotifyID        *string `db:",unique"`
	CheckedAt       *time.Time
	CheckError      string
	// PullRequestPreviews: pull requests against Branch from the same
	// repository are built as previews (#116); nil means on, the default
	// (also for sources linked before the setting existed).
	// ForkPreviews: pull requests from forks are built too (off unless
	// switched on). Both survive linking anew.
	PullRequestPreviews *bool
	ForkPreviews        bool
	// Folder is where the site is in the repository (#146), e.g. apps/web
	// in a monorepo; "" for the root. Checked with build.CleanFolder.
	Folder string
}

// siteRunRow is one run of a site: one entry per push (later also "Build
// now") that should build and publish it. A run is only recorded here;
// building it is #113, which takes queued runs and reports their end
// (internal/panel/runs.go). The panel keeps the last runs of each site and
// removes older ones. The id is ablage's (ascending in the order the runs
// were recorded, so "newest first" is by id).
//
// Status is queued, running, succeeded, failed, cancelled or skipped;
// CommitSHA is 40 hex digits; both are checked in Go (runs.go). SourceKind,
// RepositoryID (GitHub's id, external data) and Repository are the source
// as it was when the run was recorded. Everything about the commit comes
// from GitHub's signed delivery and is text for display only: Message
// (first line), AuthorName, AuthorLogin and Pusher are shortened and never
// interpreted. Detail says why a run was skipped, failed or cancelled.
type siteRunRow struct {
	ID           string
	SiteName     string `db:",ref=sites,cascade"`
	Trigger      string
	Status       string
	SourceKind   string
	RepositoryID int64
	Repository   string
	Ref          string
	CommitSHA    string
	Message      string
	AuthorName   string
	AuthorLogin  string
	Pusher       string
	Detail       string
	CreatedAt    time.Time
	StartedAt    *time.Time
	FinishedAt   *time.Time
	// Release is the version a succeeded run published.
	Release string
	// Runs of pull requests (#116): PullRequest is its number (0 for
	// pushes and "Build now"), Preview the tag of the versions it publishes
	// (not live, one per pull request; "" for runs that make a version
	// live). Runs only replace queued runs with the same Preview.
	// HeadRepository is owner/name of the fork the pull request comes
	// from ("" for the same repository); Fork marks such runs, which are
	// built without the site's variables and cache.
	PullRequest    int
	Preview        string `db:",index"`
	HeadRepository string
	Fork           bool
}

// siteRunLogRow is the log of a run's build (#115), as the panel shows it:
// size-limited by the panel, the values of the site's secret variables
// blanked out. Removed with its run (and so kept only for the runs the
// panel keeps).
type siteRunLogRow struct {
	ID        string
	RunID     string `db:",ref=site_runs,cascade,unique"`
	Log       string
	Truncated bool
	CreatedAt time.Time
}

// siteBuildSettingsRow is how a site is built (#114): at most one per site,
// removed with the site, independent of its source (unlinking keeps it).
// Variables holds the site's environment variables (names, values, which
// are secret) as JSON sealed by the panel (internal/panel/buildsettings.go
// names the purpose); never stored in the clear.
type siteBuildSettingsRow struct {
	ID        string
	SiteName  string `db:",ref=sites,cascade,unique"`
	Command   string
	Output    string
	Image     string
	Variables []byte
	UpdatedBy *string `db:",ref=users,setnull,index"`
	UpdatedAt time.Time
}

// githubDeliveryRow is a GitHub delivery already handled, so one that
// arrives again is ignored. The id is GitHub's X-GitHub-Delivery (the
// natural key: it is what a repeat is recognised by). Kept for a bounded
// time; AppID is the panel's id of the App that signed it.
type githubDeliveryRow struct {
	ID         string
	AppID      string    `db:",ref=github_apps,cascade,index"`
	ReceivedAt time.Time `db:",index"`
}

// githubRepositoryGoneRow is a repository GitHub reported as no longer
// seen by an installation (taken away from it, or deleted). The id is
// "<installation>/<repository>" with GitHub's ids. Removed when GitHub
// shows the repository again or a site is linked to it anew, and with the
// installation (InstallationID references its row, whose id is GitHub's
// installation id).
type githubRepositoryGoneRow struct {
	ID             string
	InstallationID string `db:",ref=github_installations,cascade,index"`
	RepositoryID   int64
	Since          time.Time
}

// gitDeliveryRow is a notification from a Git host already handled for a
// source (kind git), so one that arrives again is ignored. The id is
// "<source row id>/<the host's delivery id>". Kept for a bounded time.
type gitDeliveryRow struct {
	ID         string
	SourceID   string    `db:",ref=site_sources,cascade,index"`
	ReceivedAt time.Time `db:",index"`
}

// backupTargetRow is a place backups go to (#162): S3 or S3-compatible
// storage or an SFTP server (a local directory is only for the command
// line, never stored here). Kind and Settings (JSON of
// the settings that are not secret, in the form of internal/backup/target)
// are checked by the panel; Credentials is the JSON of the secret settings
// (keys, passwords), sealed by the panel (internal/panel/backups.go names
// the purpose), never stored in the clear. RepositoryID is the id the
// target got when the panel set it up.
//
// Schedule holds the daily times of backups ("03:00 15:30", "" for none),
// in the server's time zone; Keep* is the retention rule applied after
// each backup; AlertDays is after how many days without a backup that
// worked the target counts as overdue (0: never), AlertedAt is when that
// was last recorded in the activity log.
// CheckedAt and CheckError are the result of the last connection test.
// Parts are what is backed up (worker.Part*, in their order, always with
// "panel"); nil, as for targets from before #179, is everything.
type backupTargetRow struct {
	ID           string
	Name         string `db:",unique"`
	Kind         string
	Settings     string
	Credentials  []byte
	RepositoryID string
	Schedule     string
	KeepLast     int
	KeepDaily    int
	KeepWeekly   int
	KeepMonthly  int
	AlertDays    int
	AlertedAt    *time.Time
	CheckedAt    *time.Time
	CheckError   string
	CreatedBy    *string `db:",ref=users,setnull,index"`
	CreatedAt    time.Time
	UpdatedAt    time.Time
	Parts        *[]string
}

// backupRunRow is one backup run to a target as the root-side worker
// reported it. The id is the worker's id of the run (32 hex digits).
// Trigger is schedule or manual, Status succeeded or failed (checked by the
// panel). Error is what people are told about a problem of the run, in
// plain words (the panel makes it from the worker's code; the technical
// text only goes to the server log). Skipped counts the files the backup
// left out, SkippedPaths and SkippedReasons name the first few. Parts are
// the sizes of the parts backed up (nil for runs from before #179 and
// failed runs); ExcludedSites how many sites were left out.
// MailPending and ExcludedMailboxes are unused since e-mail moved to
// OwnMail (the admins' mail about a failed run, the mailboxes left out).
// Removed with its target; the panel keeps the newest runs of each target.
type backupRunRow struct {
	ID                string
	TargetID          string `db:",ref=backup_targets,cascade"`
	Trigger           string
	Status            string
	StartedAt         time.Time
	FinishedAt        time.Time
	SnapshotID        string
	Files             int64
	Bytes             int64
	NewBytes          int64
	Uploaded          int64
	Pruned            int
	Error             string
	Skipped           int64
	SkippedPaths      []string
	SkippedReasons    []string
	MailPending       bool
	Parts             []BackupRunPart
	ExcludedSites     int
	ExcludedMailboxes int
}

// backupKeyRow is the recovery key of this server's backup targets (one
// row, id backupKeyID), sealed by the panel. Shown is set once an admin
// confirmed that the key is kept safe; until then the panel hands it out.
type backupKeyRow struct {
	ID        string
	Sealed    []byte
	Shown     bool
	CreatedAt time.Time
}

// formatRow marks the storage format: a row with id formatAblage means the
// database is kept by ablage (legacy.go).
type formatRow struct {
	ID string
}

const formatAblage = "ablage"

type repos struct {
	users        *ablage.Repository[userRow]
	sessions     *ablage.Repository[sessionRow]
	tokens       *ablage.Repository[tokenRow]
	sites        *ablage.Repository[siteRow]
	siteDomains  *ablage.Repository[siteDomainRow]
	activity     *ablage.Repository[activityRow]
	settings     *ablage.Repository[settingRow]
	dnsConns     *ablage.Repository[dnsConnectionRow]
	dnsZones     *ablage.Repository[dnsZoneRow]
	domains      *ablage.Repository[domainRow]
	redirects    *ablage.Repository[redirectRow]
	orgs         *ablage.Repository[organisationRow]
	mailDomains  *ablage.Repository[mailDomainRow]
	dkimKeys     *ablage.Repository[dkimKeyRow]
	mailboxes    *ablage.Repository[mailboxRow]
	aliases      *ablage.Repository[mailAliasRow]
	pending      *ablage.Repository[pendingDeleteRow]
	appPasswords *ablage.Repository[appPasswordRow]
	grants       *ablage.Repository[grantRow]
	noForwarding *ablage.Repository[noForwardingRow]
	githubApps   *ablage.Repository[githubAppRow]
	githubInsts  *ablage.Repository[githubInstallationRow]
	sources      *ablage.Repository[siteSourceRow]
	runs         *ablage.Repository[siteRunRow]
	runLogs      *ablage.Repository[siteRunLogRow]
	buildSets    *ablage.Repository[siteBuildSettingsRow]
	deliveries   *ablage.Repository[githubDeliveryRow]
	reposGone    *ablage.Repository[githubRepositoryGoneRow]
	gitDelivs    *ablage.Repository[gitDeliveryRow]
	backupTgts   *ablage.Repository[backupTargetRow]
	backupRuns   *ablage.Repository[backupRunRow]
	backupKeys   *ablage.Repository[backupKeyRow]
	siteApps     *ablage.Repository[siteAppRow]
	appVersions  *ablage.Repository[appVersionRow]
	appEnvs      *ablage.Repository[appEnvRow]
	databases    *ablage.Repository[databaseRow]
	dbLinks      *ablage.Repository[databaseLinkRow]
	databaseCA   *ablage.Repository[databaseCARow]
	// templateInstalls: templateinstalls.go (#260).
	templateInstalls *ablage.Repository[templateInstallRow]
	format           *ablage.Repository[formatRow]
}

func newRepos(st ablage.Store) (repos, error) {
	var r repos
	var errs []error
	add := func(err error) { errs = append(errs, err) }
	var err error
	// sesam's tables (auth_*) live in the same store: users reference
	// auth_users, and one Migrate covers both.
	add(declareSignIn(st))
	r.users, err = ablage.NewRepository[userRow](st, "users")
	add(err)
	r.sessions, err = ablage.NewRepository[sessionRow](st, "sessions")
	add(err)
	r.tokens, err = ablage.NewRepository[tokenRow](st, "tokens")
	add(err)
	r.sites, err = ablage.NewRepository[siteRow](st, "sites")
	add(err)
	r.siteDomains, err = ablage.NewRepository[siteDomainRow](st, "site_domains")
	add(err)
	r.activity, err = ablage.NewRepository[activityRow](st, "activity")
	add(err)
	r.settings, err = ablage.NewRepository[settingRow](st, "settings")
	add(err)
	r.dnsConns, err = ablage.NewRepository[dnsConnectionRow](st, "dns_connections", ablage.WithUniqueIndex("user_id", "name"))
	add(err)
	r.dnsZones, err = ablage.NewRepository[dnsZoneRow](st, "dns_zones", ablage.WithUniqueIndex("connection_id", "zone"))
	add(err)
	r.domains, err = ablage.NewRepository[domainRow](st, "domains", ablage.WithUniqueIndex("user_id", "domain"))
	add(err)
	r.redirects, err = ablage.NewRepository[redirectRow](st, "redirects", ablage.WithUniqueIndex("source_domain", "source_path"))
	add(err)
	r.orgs, err = ablage.NewRepository[organisationRow](st, "organisations")
	add(err)
	r.mailDomains, err = ablage.NewRepository[mailDomainRow](st, "mail_domains")
	add(err)
	r.dkimKeys, err = ablage.NewRepository[dkimKeyRow](st, "mail_dkim_keys", ablage.WithUniqueIndex("domain", "selector"))
	add(err)
	r.mailboxes, err = ablage.NewRepository[mailboxRow](st, "mailboxes", ablage.WithUniqueIndex("domain", "local_part"))
	add(err)
	r.aliases, err = ablage.NewRepository[mailAliasRow](st, "mail_aliases", ablage.WithUniqueIndex("domain", "local_part"))
	add(err)
	r.pending, err = ablage.NewRepository[pendingDeleteRow](st, "mail_pending_deletes")
	add(err)
	r.appPasswords, err = ablage.NewRepository[appPasswordRow](st, "mailbox_app_passwords")
	add(err)
	r.grants, err = ablage.NewRepository[grantRow](st, "mailbox_grants", ablage.WithUniqueIndex("mailbox_id", "grantee_id"))
	add(err)
	r.noForwarding, err = ablage.NewRepository[noForwardingRow](st, "mailbox_no_forwarding")
	add(err)
	r.githubApps, err = ablage.NewRepository[githubAppRow](st, "github_apps")
	add(err)
	r.githubInsts, err = ablage.NewRepository[githubInstallationRow](st, "github_installations")
	add(err)
	r.sources, err = ablage.NewRepository[siteSourceRow](st, "site_sources")
	add(err)
	r.runs, err = ablage.NewRepository[siteRunRow](st, "site_runs", ablage.WithIndex("site_name", "status"),
		ablage.WithIndex("status", "site_name"))
	add(err)
	r.runLogs, err = ablage.NewRepository[siteRunLogRow](st, "site_run_logs")
	add(err)
	r.buildSets, err = ablage.NewRepository[siteBuildSettingsRow](st, "site_build_settings")
	add(err)
	r.deliveries, err = ablage.NewRepository[githubDeliveryRow](st, "github_deliveries")
	add(err)
	r.reposGone, err = ablage.NewRepository[githubRepositoryGoneRow](st, "github_repositories_gone")
	add(err)
	r.gitDelivs, err = ablage.NewRepository[gitDeliveryRow](st, "git_deliveries")
	add(err)
	r.backupTgts, err = ablage.NewRepository[backupTargetRow](st, "backup_targets")
	add(err)
	r.backupRuns, err = ablage.NewRepository[backupRunRow](st, "backup_runs", ablage.WithIndex("target_id", "finished_at"))
	add(err)
	r.backupKeys, err = ablage.NewRepository[backupKeyRow](st, "backup_keys")
	add(err)
	r.siteApps, err = ablage.NewRepository[siteAppRow](st, "site_apps")
	add(err)
	r.appVersions, err = ablage.NewRepository[appVersionRow](st, "app_versions")
	add(err)
	r.appEnvs, err = ablage.NewRepository[appEnvRow](st, "app_envs")
	add(err)
	r.databases, err = ablage.NewRepository[databaseRow](st, "databases")
	add(err)
	r.dbLinks, err = ablage.NewRepository[databaseLinkRow](st, "database_links")
	add(err)
	r.databaseCA, err = ablage.NewRepository[databaseCARow](st, "database_ca")
	add(err)
	r.templateInstalls, err = ablage.NewRepository[templateInstallRow](st, "template_installs")
	add(err)
	r.format, err = ablage.NewRepository[formatRow](st, "store_format")
	add(err)
	return r, errors.Join(errs...)
}

// with binds every repository to the transaction tx.
func (r repos) with(tx ablage.Store) repos {
	return repos{
		users:            r.users.With(tx),
		sessions:         r.sessions.With(tx),
		tokens:           r.tokens.With(tx),
		sites:            r.sites.With(tx),
		siteDomains:      r.siteDomains.With(tx),
		activity:         r.activity.With(tx),
		settings:         r.settings.With(tx),
		dnsConns:         r.dnsConns.With(tx),
		dnsZones:         r.dnsZones.With(tx),
		domains:          r.domains.With(tx),
		redirects:        r.redirects.With(tx),
		orgs:             r.orgs.With(tx),
		mailDomains:      r.mailDomains.With(tx),
		dkimKeys:         r.dkimKeys.With(tx),
		mailboxes:        r.mailboxes.With(tx),
		aliases:          r.aliases.With(tx),
		pending:          r.pending.With(tx),
		appPasswords:     r.appPasswords.With(tx),
		grants:           r.grants.With(tx),
		noForwarding:     r.noForwarding.With(tx),
		githubApps:       r.githubApps.With(tx),
		githubInsts:      r.githubInsts.With(tx),
		sources:          r.sources.With(tx),
		runs:             r.runs.With(tx),
		runLogs:          r.runLogs.With(tx),
		buildSets:        r.buildSets.With(tx),
		deliveries:       r.deliveries.With(tx),
		reposGone:        r.reposGone.With(tx),
		gitDelivs:        r.gitDelivs.With(tx),
		backupTgts:       r.backupTgts.With(tx),
		backupRuns:       r.backupRuns.With(tx),
		backupKeys:       r.backupKeys.With(tx),
		siteApps:         r.siteApps.With(tx),
		appVersions:      r.appVersions.With(tx),
		appEnvs:          r.appEnvs.With(tx),
		databases:        r.databases.With(tx),
		dbLinks:          r.dbLinks.With(tx),
		databaseCA:       r.databaseCA.With(tx),
		templateInstalls: r.templateInstalls.With(tx),
		format:           r.format.With(tx),
	}
}
