package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// stampLayout is the timestamp every version ID starts with.
const stampLayout = "20060102T150405.000Z"

// ---- Output types ----

type versionInfo struct {
	ID           string `json:"id" jsonschema:"version id; pass it to make_version_live"`
	CreatedAt    string `json:"created_at" jsonschema:"when the version was published, RFC 3339 (UTC)"`
	Kind         string `json:"kind" jsonschema:"static (files) or app. A site keeps the versions of the kind it had before change_site_kind; a version of the other kind than the site can't be made live"`
	Live         bool   `json:"live" jsonschema:"whether visitors currently see this version"`
	NeverLive    bool   `json:"never_live" jsonschema:"published without being made live, and not live since"`
	PreviewURL   string `json:"preview_url" jsonschema:"address where this version can be opened, live or not; anyone with it can open the version, so share it only with people who should see it. Empty when the administrator has not set a domain for previews"`
	RestoredFrom string `json:"restored_from,omitempty" jsonschema:"id of the version in a backup this one was restored from (restore_site_version_from_backup)"`
	// App versions only.
	AppState     string `json:"app_state,omitempty" jsonschema:"apps only: ready, switching (being made live) or failed (making it live failed, see app_message)"`
	AppMessage   string `json:"app_message,omitempty" jsonschema:"apps only: why making the version live failed"`
	AppImageGone bool   `json:"app_needs_build,omitempty" jsonschema:"apps only: the version was removed to make room and must be built again before it can go live"`
	AppImage     string `json:"app_image,omitempty" jsonschema:"apps only: the ready-made image the version was fetched from"`
	AppDigest    string `json:"app_image_digest,omitempty" jsonschema:"apps only: the digest the registry gave for that image (sha256:…); pin it with image@digest to run exactly this version again"`
}

type appSettingsInfo struct {
	HealthPath           string `json:"health_path" jsonschema:"path asked for to see whether a new version answers (any answer from 200 to 399 counts), e.g. / or /health"`
	HealthTimeoutSeconds int    `json:"health_timeout_seconds" jsonschema:"how long a new version may take to answer before going live is given up and the live version stays (5 to 600)"`
	Preset               string `json:"preset" jsonschema:"how a source without a Dockerfile is built: astro, nextjs, or empty to recognise it"`
	Dockerfile           string `json:"dockerfile,omitempty" jsonschema:"path in the repository of the Dockerfile the app is built from, one of the dockerfiles propose_site_build_settings lists (e.g. apps/web/Dockerfile); the build still runs from the root of the repository. Empty: the Dockerfile in the site's folder, else the one at the root, else a preset"`
	Port                 int    `json:"port,omitempty" jsonschema:"port the app listens on; it is also given to the app as PORT. Omit (0) to take the one the app's image declares, else 8080"`
	Image                string `json:"image,omitempty" jsonschema:"ready-made image the app runs instead of being built from a repository, e.g. nginx:1.27, ghcr.io/acme/app:1.2 or with @sha256:… to pin it; public registries only. Empty: the app is built from its linked repository"`
}

// appSettingsView is appSettingsInfo as shown, with the app's variables.
type appSettingsView struct {
	appSettingsInfo
	Variables []appVariableInfo `json:"variables" jsonschema:"environment variables of the running app (set_site_app_variables); secret values are never shown, only their names"`
}

type siteInfo struct {
	Name                   string           `json:"name" jsonschema:"site name"`
	Domains                []string         `json:"domains" jsonschema:"domains the site is served on"`
	Owner                  string           `json:"owner" jsonschema:"user who owns the site"`
	LiveVersion            string           `json:"live_version" jsonschema:"id of the live version; empty until something was published"`
	Versions               []versionInfo    `json:"versions" jsonschema:"all kept versions, newest first"`
	BackupExcluded         bool             `json:"backup_excluded" jsonschema:"whether the site's versions are left out of backups (set_site_backup_excluded)"`
	BackupExclusionOffered bool             `json:"backup_exclusion_offered" jsonschema:"whether leaving the site out of backups applies: you may change the site and a backup target backs up sites, or it is left out already"`
	Kind                   string           `json:"kind" jsonschema:"static (files) or app (a program that keeps running and answers requests)"`
	App                    *appSettingsView `json:"app,omitempty" jsonschema:"settings of an app site"`
}

type siteOutput struct {
	Site siteInfo `json:"site"`
}

type sitesOutput struct {
	Sites []siteInfo `json:"sites"`
}

func siteView(s panel.Site) siteInfo {
	out := siteInfo{Name: s.Name, Domains: s.Domains, Owner: s.Owner, LiveVersion: s.Current, Versions: []versionInfo{},
		BackupExcluded: s.BackupExcluded, BackupExclusionOffered: s.BackupExclusionOffered, Kind: s.Kind}
	if s.App != nil {
		out.App = &appSettingsView{appSettingsInfo: appSettingsInfo{HealthPath: s.App.HealthPath,
			HealthTimeoutSeconds: s.App.HealthTimeoutSeconds, Preset: s.App.Preset, Dockerfile: s.App.Dockerfile, Port: s.App.Port, Image: s.App.Image},
			Variables: appVariablesOut(s.App.Variables)}
	}
	if out.Domains == nil {
		out.Domains = []string{}
	}
	for _, pv := range s.Versions { // newest first
		id := pv.ID
		v := versionInfo{ID: id, Kind: pv.Kind, Live: pv.Live, NeverLive: pv.Pending, PreviewURL: pv.PreviewURL, RestoredFrom: pv.RestoredFrom}
		if pv.App != nil {
			v.AppState, v.AppMessage, v.AppImageGone = pv.App.State, pv.App.Message, pv.App.ImageGone
			v.AppImage, v.AppDigest = pv.App.From, pv.App.FromDigest
		}
		if len(id) >= len(stampLayout) {
			if t, err := time.Parse(stampLayout, id[:len(stampLayout)]); err == nil {
				v.CreatedAt = t.UTC().Format(time.RFC3339)
			}
		}
		out.Versions = append(out.Versions, v)
	}
	return out
}

// ---- Registration ----

// add registers a tool whose handler gets the authenticated call. Failures
// of the panel become tool errors (isError, no structured output) the model
// can read; anything unexpected is logged and only reported generically.
func add[In, Out any](s *sdk.Server, t *sdk.Tool, fn func(ctx context.Context, c call, in In) (Out, error)) {
	sdk.AddTool(s, t, func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
		var zero Out
		c, ok := callFrom(ctx)
		if !ok {
			return nil, zero, errors.New("Please sign in.")
		}
		out, err := fn(ctx, c, in)
		if err != nil {
			return nil, zero, readable(t.Name, err)
		}
		return nil, out, nil
	})
}

// plainError is a mistake in the caller's arguments found by this package.
type plainError string

func (e plainError) Error() string { return string(e) }

// readable turns an error into the sentence the model gets to see.
func readable(tool string, err error) error {
	var pe plainError
	switch {
	case errors.As(err, &pe):
		return errors.New(capitalize(pe.Error()))
	case panel.KindOf(err) == panel.Internal:
		slog.Error("mcp tool failed", "tool", tool, "err", err)
		return errors.New("Something went wrong on the server.")
	}
	return errors.New(capitalize(err.Error()))
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func ptr(b bool) *bool { return &b }

// annotations: readOnly tools change nothing; destructive tools remove or
// replace something that cannot simply be undone.
func annotations(title string, readOnly, destructive, idempotent bool) *sdk.ToolAnnotations {
	a := &sdk.ToolAnnotations{Title: title, ReadOnlyHint: readOnly, IdempotentHint: idempotent, OpenWorldHint: ptr(false)}
	if !readOnly {
		a.DestructiveHint = ptr(destructive)
	}
	return a
}

// ---- Tools ----

type noInput struct{}

type siteInput struct {
	Site string `json:"site" jsonschema:"site name as shown by list_sites"`
}

type createSiteInput struct {
	Name    string           `json:"name" jsonschema:"new site name: lowercase letters, digits and hyphens, at most 63 characters; it identifies the site in every other tool and is not a domain"`
	Domains []string         `json:"domains" jsonschema:"domains to serve the site on, e.g. example.com and www.example.com; may be empty. Each domain can belong to only one site and must point at this server through DNS"`
	Kind    string           `json:"kind,omitempty" jsonschema:"static (default): files are published to it; app: a program built from the site's source (its Dockerfile, or an Astro or Next.js project) or a ready-made image (image) that keeps running. Apps exist only when the server can run them"`
	Image   string           `json:"image,omitempty" jsonschema:"kind app only: a ready-made image to run instead of building a repository, e.g. nginx:1.27 or ghcr.io/acme/app:1.2 (public registries only); it is fetched at once and goes live when it answers"`
	App     *appSettingsInfo `json:"app,omitempty" jsonschema:"settings of an app site (kind app only); empty fields get their defaults"`
}

type setSiteImageInput struct {
	Site  string `json:"site" jsonschema:"name of an app site"`
	Image string `json:"image" jsonschema:"ready-made image to run, e.g. nginx:1.27, ghcr.io/acme/app:1.2, or name@sha256:… to pin one version; public registries only. Empty removes the image, so the app is built from a repository linked to it later"`
}

type appVariableInfo struct {
	Name   string `json:"name"`
	Value  string `json:"value,omitempty" jsonschema:"empty for secret variables: their values are never shown again"`
	Secret bool   `json:"secret"`
}

func appVariablesOut(in []panel.AppVariable) []appVariableInfo {
	out := make([]appVariableInfo, 0, len(in))
	for _, v := range in {
		out = append(out, appVariableInfo{Name: v.Name, Value: v.Value, Secret: v.Secret})
	}
	return out
}

type appVariableInput struct {
	Name   string  `json:"name" jsonschema:"upper-case letters, digits and _, e.g. API_URL; PORT, HOSTNAME, HOME, PATH and names starting with LD_ or OWNPANEL_ are set by the server"`
	Value  *string `json:"value,omitempty" jsonschema:"one line of text; omit to keep the value the variable has now (secret values need not be given again); a new variable needs one"`
	Secret bool    `json:"secret,omitempty" jsonschema:"true: the value is stored encrypted, never shown again and hidden in the app's output (at least 4 characters)"`
}

type setAppVariablesInput struct {
	Site      string             `json:"site" jsonschema:"name of an app site"`
	Variables []appVariableInput `json:"variables" jsonschema:"the complete list: variables left out are removed"`
}

type appSettingsInput struct {
	Site                 string  `json:"site" jsonschema:"name of an app site"`
	HealthPath           string  `json:"health_path" jsonschema:"path asked for to see whether a new version answers (any answer from 200 to 399 counts), e.g. / or /health"`
	HealthTimeoutSeconds int     `json:"health_timeout_seconds" jsonschema:"how long a new version may take to answer before going live is given up and the live version stays (5 to 600)"`
	Preset               string  `json:"preset" jsonschema:"how a source without a Dockerfile is built: astro, nextjs, or empty to recognise it"`
	Dockerfile           *string `json:"dockerfile,omitempty" jsonschema:"path in the repository of the Dockerfile the app is built from, one of the dockerfiles propose_site_build_settings lists (e.g. apps/web/Dockerfile); the build still runs from the root of the repository. Omit to keep the one chosen; empty for the Dockerfile in the site's folder, else the one at the root, else a preset"`
	Port                 *int    `json:"port,omitempty" jsonschema:"port the app listens on; it is also given to the app as PORT. Omit to keep the port it has; 0 for the one the app's image declares, else 8080"`
}

type setDomainsInput struct {
	Name    string   `json:"name" jsonschema:"site name"`
	Domains []string `json:"domains" jsonschema:"the complete new list of domains; domains not listed are removed from the site"`
}

type deleteSiteInput struct {
	Name        string `json:"name" jsonschema:"name of the site to delete"`
	ConfirmName string `json:"confirm_name" jsonschema:"must be exactly the same as name; confirms that the whole site should be deleted"`
	// Databases linked only to the site, deleted with it.
	DeleteDatabases []string `json:"delete_databases,omitempty" jsonschema:"databases linked only to this site (list_site_databases) to delete with it, with all their data; needs delete_data true"`
	DeleteData      bool     `json:"delete_data,omitempty" jsonschema:"true confirms that the data of delete_databases is deleted"`
}

type deleteSiteOutput struct {
	Deleted string `json:"deleted" jsonschema:"name of the deleted site"`
	// DatabasesDeleted and DatabasesKept: what happened to its databases.
	DatabasesDeleted []string `json:"databases_deleted,omitempty" jsonschema:"databases deleted with it"`
	DatabasesKept    []string `json:"databases_kept,omitempty" jsonschema:"databases it was linked to that are kept (delete them with delete_database when no longer needed)"`
}

type siteDatabasesOutput struct {
	Databases []panel.SiteDatabase `json:"databases" jsonschema:"databases linked to the site; only: no other site uses it; can_delete: it can be deleted with the site"`
}

type makeLiveInput struct {
	Site    string `json:"site" jsonschema:"site name"`
	Version string `json:"version,omitempty" jsonschema:"version id from get_site; leave empty to go back to the version before the live one"`
}

type publishInput struct {
	Site  string `json:"site" jsonschema:"name of an existing site"`
	Files []File `json:"files" jsonschema:"all files of the new version; files of earlier versions are not carried over"`
	Live  *bool  `json:"live,omitempty" jsonschema:"make the new version live at once (default true). false keeps the current version live: the new one can be opened at its preview_url and made live later with make_version_live"`
}

type uploadLinkInput struct {
	Site string `json:"site" jsonschema:"site name as shown by list_sites"`
	Live *bool  `json:"live,omitempty" jsonschema:"make the uploaded version live at once (default true); false only adds it, like publish_files with live false"`
}

type buildSiteInput struct {
	Site    string            `json:"site" jsonschema:"name of an existing site"`
	Files   []File            `json:"files" jsonschema:"every file of the source, e.g. package.json, package-lock.json, index.html, src/main.js"`
	Command string            `json:"command" jsonschema:"build command, run with sh in the source folder; one command per line, e.g. npm ci then npm run build"`
	Output  string            `json:"output" jsonschema:"folder with the built site, relative to the source, e.g. dist; . for the source itself"`
	Image   string            `json:"image" jsonschema:"build image: node-24 or node-22"`
	Env     map[string]string `json:"env,omitempty" jsonschema:"environment variables for the build command"`
	Secrets map[string]string `json:"secrets,omitempty" jsonschema:"more environment variables whose values are blanked out of the log (keys, tokens)"`
	Live    *bool             `json:"live,omitempty" jsonschema:"make the new version live at once (default true); false keeps the current version live, the new one can be opened at its preview_url"`
}

type buildSiteOutput struct {
	Status     string `json:"status" jsonschema:"succeeded, failed, cancelled or skipped (a newer build of the site replaced it)"`
	Reason     string `json:"reason,omitempty" jsonschema:"why it failed: exit (the command failed), timeout, memory, disk, output (the output folder is missing or cannot be published), source, internal"`
	Message    string `json:"message,omitempty" jsonschema:"what happened, for people"`
	ExitCode   int    `json:"exit_code,omitempty" jsonschema:"exit code of the build command when reason is exit"`
	LogTail    string `json:"log_tail,omitempty" jsonschema:"the end of the build's log, with secrets blanked out"`
	Version    string `json:"version,omitempty" jsonschema:"id of the new version after success"`
	Live       bool   `json:"live" jsonschema:"whether the new version is what visitors see now"`
	PreviewURL string `json:"preview_url,omitempty" jsonschema:"address where the new version can be opened; empty when there is no domain for previews"`
}

type publishOutput struct {
	Site       siteInfo `json:"site"`
	Version    string   `json:"version" jsonschema:"id of the new version"`
	Live       bool     `json:"live" jsonschema:"whether the new version is what visitors see now"`
	PreviewURL string   `json:"preview_url" jsonschema:"address where the new version can be opened; empty when the administrator has not set a domain for previews"`
}

type domainInfo struct {
	Domain string   `json:"domain" jsonschema:"the domain"`
	State  string   `json:"state" jsonschema:"points_here (ready), points_elsewhere (DNS points to another server), no_record (no DNS record yet) or lookup_failed (could not be checked, try again later)"`
	Found  []string `json:"found" jsonschema:"addresses the domain currently points to"`
}

type domainsOutput struct {
	Domains []domainInfo `json:"domains"`
}

type uploadLinkOutput struct {
	URL         string `json:"url" jsonschema:"one-time upload address"`
	CurlCommand string `json:"curl_command" jsonschema:"ready-to-run command; replace site.zip with the path of the archive"`
	ExpiresAt   string `json:"expires_at" jsonschema:"when the link stops working, RFC 3339 (UTC)"`
	MaxSizeMB   int    `json:"max_size_mb" jsonschema:"largest archive accepted"`
}

func newServer(p *panel.Service, version string) *sdk.Server {
	s := sdk.NewServer(
		&sdk.Implementation{Name: "ownpanel", Title: "ownpanel", Version: version},
		&sdk.ServerOptions{Instructions: instructions},
	)

	add(s, &sdk.Tool{
		Name:  "list_sites",
		Title: "List sites",
		Description: "List the web sites you can manage in ownpanel, sorted by name. " +
			"Use it first to see what exists. Returns for each site its name, domains, owner, " +
			"the id of the live version and all kept versions (newest first, each with the address where it can be opened).",
		Annotations: annotations("List sites", true, false, true),
	}, func(ctx context.Context, c call, _ noInput) (sitesOutput, error) {
		sites, err := p.Sites(ctx, c.actor)
		if err != nil {
			return sitesOutput{}, err
		}
		out := sitesOutput{Sites: []siteInfo{}}
		for _, site := range sites {
			out.Sites = append(out.Sites, siteView(site))
		}
		return out, nil
	})

	add(s, &sdk.Tool{
		Name:  "get_site",
		Title: "Show a site",
		Description: "Show one site: its name, domains, owner, the id of the live version and all kept versions " +
			"(newest first, with publish time, whether each is live and the address where it can be opened). " +
			"Use it to find version ids for make_version_live.",
		Annotations: annotations("Show a site", true, false, true),
	}, func(ctx context.Context, c call, in siteInput) (siteOutput, error) {
		site, err := p.Site(ctx, c.actor, in.Site)
		return siteOutput{siteView(site)}, err
	})

	add(s, &sdk.Tool{
		Name:  "create_site",
		Title: "Create a site",
		Description: "Create a new, empty site that you own. The name identifies the site in all other tools; " +
			"the domains are the addresses visitors use. Nothing is served until files are published with " +
			"publish_files or create_upload_link. HTTPS certificates are requested automatically once a domain " +
			"points at this server. Fails if the name or a domain is already taken.",
		Annotations: annotations("Create a site", false, false, false),
	}, func(ctx context.Context, c call, in createSiteInput) (siteOutput, error) {
		if in.Domains == nil {
			in.Domains = []string{}
		}
		// SaveSite also updates existing sites; creating must not.
		if _, err := p.Site(ctx, c.actor, in.Name); err == nil {
			return siteOutput{}, plainError(fmt.Sprintf("the site name %q is already taken; use set_site_domains to change an existing site", in.Name))
		} else if panel.KindOf(err) != panel.NotFound {
			return siteOutput{}, err
		}
		switch in.Kind {
		case "", "static":
			if in.App != nil || in.Image != "" {
				return siteOutput{}, plainError(`app settings and images are only for kind "app"`)
			}
		case "app":
			var set panel.AppSettings
			if in.App != nil {
				set = panel.AppSettings{HealthPath: in.App.HealthPath, HealthTimeoutSeconds: in.App.HealthTimeoutSeconds, Preset: in.App.Preset, Dockerfile: in.App.Dockerfile, Port: in.App.Port, Image: in.App.Image}
			}
			if in.Image != "" {
				if set.Image != "" && set.Image != in.Image {
					return siteOutput{}, plainError("give the image once, as image")
				}
				set.Image = in.Image
			}
			site, err := p.CreateAppSite(ctx, c.actor, in.Name, in.Domains, set)
			return siteOutput{siteView(site)}, err
		default:
			return siteOutput{}, plainError(`kind must be "static" or "app"`)
		}
		site, err := p.SaveSite(ctx, c.actor, in.Name, in.Domains)
		return siteOutput{siteView(site)}, err
	})

	add(s, &sdk.Tool{
		Name:  "set_site_image",
		Title: "Run a ready-made image as an app",
		Description: "Make an app site run a ready-made image (e.g. nginx:1.27 or ghcr.io/acme/app:1.2, from a public registry) " +
			"instead of building a repository, and fetch it now: like every build it becomes a new version that goes live once " +
			"it answers its health check. Refused while a repository is linked to the site. start_site_build fetches the tag " +
			"again later; each version records the digest it got (get_site), so going back works as usual. An empty image " +
			"removes it. Returns the site.",
		Annotations: annotations("Run a ready-made image as an app", false, false, false),
	}, func(ctx context.Context, c call, in setSiteImageInput) (siteOutput, error) {
		site, err := p.SetSiteImage(ctx, c.actor, in.Site, in.Image)
		return siteOutput{siteView(site)}, err
	})

	add(s, &sdk.Tool{
		Name:  "set_site_app_settings",
		Title: "Change the settings of an app site",
		Description: "Set how a site that runs as an app is checked when a new version goes live (health_path, " +
			"health_timeout_seconds), which Dockerfile of the repository it is built from (dockerfile, one that " +
			"propose_site_build_settings lists), how a source without a Dockerfile is built (preset) and the port it listens on " +
			"(port). Every field is replaced; empty ones get their defaults. A new check reaches the running version " +
			"without a restart. A new port restarts the live version without downtime: it starts again next to the " +
			"running one and visitors move once it answers; if it does not, nothing is changed and the error says why. " +
			"Returns the site.",
		Annotations: annotations("Change the settings of an app site", false, true, true),
	}, func(ctx context.Context, c call, in appSettingsInput) (siteOutput, error) {
		site, err := p.SetSiteAppSettings(ctx, c.actor, in.Site, panel.AppSettingsInput{HealthPath: in.HealthPath,
			HealthTimeoutSeconds: in.HealthTimeoutSeconds, Preset: in.Preset, Dockerfile: in.Dockerfile, Port: in.Port})
		return siteOutput{siteView(site)}, err
	})

	add(s, &sdk.Tool{
		Name:  "set_site_app_variables",
		Title: "Change the variables of an app",
		Description: "Replace the environment variables a site that runs as an app gets while it runs (not those of " +
			"its build): the complete list, variables left out are removed; omit a value to keep the current one. " +
			"Secret values are stored encrypted, never shown again and hidden in the app's output. The live version " +
			"restarts without downtime: it starts again with the new variables next to the running one and visitors " +
			"move once it answers; if it does not, nothing is changed and the error says why. Returns the site.",
		Annotations: annotations("Change the variables of an app", false, true, true),
	}, func(ctx context.Context, c call, in setAppVariablesInput) (siteOutput, error) {
		vars := make([]panel.AppVariableInput, 0, len(in.Variables))
		for _, v := range in.Variables {
			vars = append(vars, panel.AppVariableInput{Name: v.Name, Value: v.Value, Secret: v.Secret})
		}
		site, err := p.SetSiteAppVariables(ctx, c.actor, in.Site, vars)
		return siteOutput{siteView(site)}, err
	})

	add(s, &sdk.Tool{
		Name:  "set_site_domains",
		Title: "Set the domains of a site",
		Description: "Replace the whole list of domains of an existing site with the given list. Domains that are " +
			"not listed stop being served. Safe to repeat with the same list. Returns the updated site.",
		Annotations: annotations("Set the domains of a site", false, true, true),
	}, func(ctx context.Context, c call, in setDomainsInput) (siteOutput, error) {
		if in.Domains == nil {
			in.Domains = []string{}
		}
		if _, err := p.Site(ctx, c.actor, in.Name); err != nil {
			return siteOutput{}, err // SaveSite would create a missing site instead
		}
		site, err := p.SaveSite(ctx, c.actor, in.Name, in.Domains)
		return siteOutput{siteView(site)}, err
	})

	add(s, &sdk.Tool{
		Name:  "delete_site",
		Title: "Delete a site",
		Description: "Permanently delete a site: it stops being served and all its files and versions are removed. " +
			"This cannot be undone. Only call it when the user clearly asked for it, and pass the site name " +
			"again as confirm_name. Databases linked to it are kept unless named in delete_databases (with delete_data " +
			"true; ask the user, list_site_databases shows them); the answer names the ones kept.",
		Annotations: annotations("Delete a site", false, true, false),
	}, func(ctx context.Context, c call, in deleteSiteInput) (deleteSiteOutput, error) {
		if in.ConfirmName != in.Name {
			return deleteSiteOutput{}, plainError(fmt.Sprintf("not deleted: confirm_name %q does not match name %q; repeat the exact site name in confirm_name to delete the site", in.ConfirmName, in.Name))
		}
		linked, err := p.SiteDatabases(ctx, c.actor, in.Name)
		if err != nil {
			return deleteSiteOutput{}, err
		}
		if err := p.DeleteSiteWith(ctx, c.actor, in.Name, panel.DeleteSiteInput{Databases: in.DeleteDatabases, DeleteData: in.DeleteData}); err != nil {
			return deleteSiteOutput{}, err
		}
		out := deleteSiteOutput{Deleted: in.Name, DatabasesDeleted: in.DeleteDatabases}
		for _, d := range linked {
			if !slices.Contains(in.DeleteDatabases, d.Name) {
				out.DatabasesKept = append(out.DatabasesKept, d.Name)
			}
		}
		return out, nil
	})

	add(s, &sdk.Tool{
		Name:  "list_site_databases",
		Title: "List the databases of a site",
		Description: "The databases linked to a site, and whether each is used by this site only (it can then be deleted " +
			"together with the site: delete_site with delete_databases).",
		Annotations: annotations("List the databases of a site", true, false, true),
	}, func(ctx context.Context, c call, in siteInput) (siteDatabasesOutput, error) {
		v, err := p.SiteDatabases(ctx, c.actor, in.Site)
		return siteDatabasesOutput{Databases: v}, err
	})

	add(s, &sdk.Tool{
		Name:  "make_version_live",
		Title: "Make a version live",
		Description: "Switch a site to one of its kept versions, for example to undo a bad publish or to make a version " +
			"live that was published with live false. Without a version it goes back to the last version before the live " +
			"one that was live itself. Takes effect immediately and keeps all versions. Safe to repeat. Get version ids " +
			"from get_site. For an app site the version is started first and must answer its health check; only then " +
			"do visitors reach it and the old one is stopped. If it does not answer in time, the live version stays " +
			"and the version is marked failed (this can take up to the site's health_timeout_seconds).",
		Annotations: annotations("Make a version live", false, false, true),
	}, func(ctx context.Context, c call, in makeLiveInput) (siteOutput, error) {
		site, err := p.MakeLive(ctx, c.actor, in.Site, in.Version)
		return siteOutput{siteView(site)}, err
	})

	add(s, &sdk.Tool{
		Name:  "publish_files",
		Title: "Publish files",
		Description: "Publish a small static site by giving its files directly. This is the usual way to publish what you " +
			"wrote yourself. The files become a new version that goes live at once, unless live is false: then the " +
			"current version stays live and the new one can be checked at its preview_url first, then made live with " +
			"make_version_live. The files replace the previous version completely, so include every file of the site " +
			"(at least index.html). Paths are relative to the site root. Limits: 2000 files, 10 MB in total after " +
			"decoding. For larger sites use create_upload_link. The site must already exist (create_site). Returns the " +
			"site, the new version and its preview address.",
		Annotations: annotations("Publish files", false, false, false),
	}, func(ctx context.Context, c call, in publishInput) (publishOutput, error) {
		data, err := buildArchive(in.Files)
		if err != nil {
			return publishOutput{}, plainError(err.Error())
		}
		pub, err := p.PublishVersion(ctx, c.actor, in.Site, bytes.NewReader(data), in.Live == nil || *in.Live)
		return publishOutput{Site: siteView(pub.Site), Version: pub.Release, Live: pub.Live, PreviewURL: pub.PreviewURL}, err
	})

	add(s, &sdk.Tool{
		Name:  "check_site_domains",
		Title: "Check the domains of a site",
		Description: "Check for each domain of a site whether its DNS points at this server, which is needed before visitors " +
			"can reach the site and a HTTPS certificate can be issued. Use it after create_site or set_site_domains, " +
			"or when a site cannot be reached. Returns each domain with its state and the addresses it points to. " +
			"DNS changes can take a while to spread, so check again later when a domain does not point here yet.",
		Annotations: annotations("Check the domains of a site", true, false, true),
	}, func(ctx context.Context, c call, in siteInput) (domainsOutput, error) {
		list, err := p.DomainStatuses(ctx, c.actor, in.Site)
		if err != nil {
			return domainsOutput{}, err
		}
		out := domainsOutput{Domains: []domainInfo{}}
		for _, d := range list {
			found := d.Found
			if found == nil {
				found = []string{}
			}
			out.Domains = append(out.Domains, domainInfo{Domain: d.Domain, State: d.State, Found: found})
		}
		return out, nil
	})

	add(s, &sdk.Tool{
		Name:  "create_upload_link",
		Title: "Create an upload link",
		Description: "Create a one-time upload link for publishing a large site as a .zip or .tar.gz archive (up to 512 MB). " +
			"Use it when the site is too big for publish_files or already exists as an archive. Returns the URL and a " +
			"ready-to-run curl command: run it where the archive is, with the file path filled in. The link works once, " +
			"for 15 minutes, only for this site, and publishes as you. Treat the URL like a password. With live false " +
			"the uploaded version is not made live; the answer of the upload lists its preview_url.",
		Annotations: annotations("Create an upload link", false, false, false),
	}, func(ctx context.Context, c call, in uploadLinkInput) (uploadLinkOutput, error) {
		link, err := p.CreateUploadLink(ctx, c.actor, in.Site, in.Live == nil || *in.Live)
		if err != nil {
			return uploadLinkOutput{}, err
		}
		url := c.baseURL + "/api/uploads/" + link.ID
		return uploadLinkOutput{
			URL:         url,
			CurlCommand: fmt.Sprintf("curl --fail-with-body -X POST --data-binary @site.zip '%s'", url),
			ExpiresAt:   link.ExpiresAt.UTC().Format(time.RFC3339),
			MaxSizeMB:   512,
		}, nil
	})

	add(s, &sdk.Tool{
		Name:  "build_site",
		Title: "Build a site from its source",
		Description: "Build a site from its source files on the server and publish the result as a new version. Only for " +
			"administrators. Give every file of the source (e.g. package.json, the lock file, src/...), the build command " +
			"(run with sh in the source folder, stops at the first failing line, e.g. \"npm ci\\nnpm run build\"), the output " +
			"folder (e.g. dist) and the image (node-24 or node-22). The build runs isolated, with limited time, memory and " +
			"network; it can download packages. The tool answers when the build has ended, which can take minutes. With " +
			"live false the current version stays live and the new one can be checked at its preview_url first. A failed " +
			"build changes nothing; the answer says why and shows the end of the build's log. Only one build of a site " +
			"runs at a time; a newer one replaces one that waits. Limits of the source: 2000 files, 10 MB.",
		Annotations: annotations("Build a site from its source", false, false, false),
	}, func(ctx context.Context, c call, in buildSiteInput) (buildSiteOutput, error) {
		data, err := buildArchive(in.Files)
		if err != nil {
			return buildSiteOutput{}, plainError(err.Error())
		}
		settings := panel.BuildSettings{Command: in.Command, Output: in.Output, Image: in.Image, Env: in.Env, Secrets: in.Secrets}
		res, err := p.BuildSiteFromUpload(ctx, c.actor, in.Site, bytes.NewReader(data), settings, in.Live == nil || *in.Live)
		if err != nil && (res.Status == "" || (panel.CodeOf(err) == "" && panel.KindOf(err) != panel.NotSynced)) {
			return buildSiteOutput{}, err
		}
		out := buildSiteOutput{Status: res.Status, Reason: res.Reason, Message: res.Message, ExitCode: res.ExitCode, LogTail: res.LogTail}
		if err != nil {
			out.Message = capitalize(err.Error())
		}
		if pub := res.Publication; pub != nil {
			out.Version, out.Live, out.PreviewURL = pub.Release, pub.Live, pub.PreviewURL
		}
		return out, nil
	})

	return s
}
