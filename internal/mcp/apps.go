package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Sites that run as an app: their state, what they use, their output, and
// restarting or stopping them. A site that does not run as an app answers
// "not found", like a missing one.

type appVersionInfo struct {
	Version       string          `json:"version"`
	Live          bool            `json:"live" jsonschema:"the version visitors get"`
	State         string          `json:"state" jsonschema:"running, starting, restarting (it ended by itself and starts again at retry_at), crash_loop (it keeps ending), failed (it could not be started), stopped, paused (the server stopped every app while its protection is missing) or unknown"`
	Since         string          `json:"since,omitempty" jsonschema:"when the state began"`
	Stopped       bool            `json:"stopped" jsonschema:"someone stopped it; it stays stopped until restart_site_app"`
	StartedAt     string          `json:"started_at,omitempty"`
	RetryAt       string          `json:"retry_at,omitempty"`
	Restarts      int             `json:"restarts" jsonschema:"how often it was started again after it ended by itself"`
	ExitCode      int             `json:"exit_code,omitempty" jsonschema:"how it ended last"`
	OutOfMemory   bool            `json:"out_of_memory,omitempty" jsonschema:"it ended last because it used more than its memory"`
	Message       string          `json:"message,omitempty" jsonschema:"what went wrong last"`
	Health        string          `json:"health,omitempty" jsonschema:"result of its health check: starting, healthy or unhealthy; empty without a check"`
	HealthMessage string          `json:"health_message,omitempty"`
	LongUnhealthy bool            `json:"long_unhealthy,omitempty" jsonschema:"unhealthy for five minutes or more"`
	Limits        panel.AppLimits `json:"limits" jsonschema:"what it may use: memory in bytes, processor time in thousandths of a CPU, processes, and how much of its output is kept"`
	Usage         *panel.AppUsage `json:"usage,omitempty" jsonschema:"what it uses now, measured every few seconds; absent while it does not run"`
}

type siteAppOutput struct {
	Site     string           `json:"site"`
	Versions []appVersionInfo `json:"versions" jsonschema:"the live version first"`
}

func appVersionOut(v panel.AppVersion) appVersionInfo {
	return appVersionInfo{Version: v.Version, Live: v.Live, State: v.State, Since: v.Since, Stopped: v.Stopped,
		StartedAt: v.StartedAt, RetryAt: v.RetryAt, Restarts: v.Restarts, ExitCode: v.ExitCode, OutOfMemory: v.OutOfMemory,
		Message: v.Message, Health: v.Health, HealthMessage: v.HealthMessage, LongUnhealthy: v.LongUnhealthy,
		Limits: v.Limits, Usage: v.Usage}
}

func siteAppOut(a panel.SiteApp) siteAppOutput {
	out := siteAppOutput{Site: a.Site, Versions: []appVersionInfo{}}
	for _, v := range a.Versions {
		out.Versions = append(out.Versions, appVersionOut(v))
	}
	return out
}

type appVersionInput struct {
	Site    string `json:"site" jsonschema:"site name as shown by list_sites"`
	Version string `json:"version,omitempty" jsonschema:"a version from get_site_app; default the live one"`
}

type appLogInput struct {
	Site    string `json:"site" jsonschema:"site name as shown by list_sites"`
	Version string `json:"version,omitempty" jsonschema:"a version from get_site_app; default the live one"`
	Bytes   int    `json:"bytes,omitempty" jsonschema:"how much of the end of the log, default 64 KB, at most 256 KB"`
}

type appLogOutput struct {
	Site    string             `json:"site"`
	Version string             `json:"version"`
	Lines   []panel.AppLogLine `json:"lines" jsonschema:"oldest first; each with its time and text"`
}

type appsOverviewOutput struct {
	Apps []appOverviewInfo `json:"apps"`
}

type appOverviewInfo struct {
	Site     string           `json:"site"`
	Owner    string           `json:"owner"`
	Known    bool             `json:"known" jsonschema:"false: no site of this name exists (its app is being removed)"`
	Versions []appVersionInfo `json:"versions"`
}

func addAppTools(s *sdk.Server, p *panel.Service) {
	add(s, &sdk.Tool{
		Name:  "get_site_app",
		Title: "Show the state of a site's app",
		Description: "For a site that runs as an app: every version the server runs or keeps stopped, the live one " +
			"first, with its state and since when, restarts, how it ended last, its health check, and its memory, " +
			"processor and process use against its limits. A site that does not run as an app answers not found.",
		Annotations: annotations("Show the state of a site's app", true, false, true),
	}, func(ctx context.Context, c call, in siteInput) (siteAppOutput, error) {
		a, err := p.SiteApp(ctx, c.actor, in.Site)
		return siteAppOut(a), err
	})

	add(s, &sdk.Tool{
		Name:  "read_site_app_log",
		Title: "Read the output of a site's app",
		Description: "Read the end of what a version of a site's app printed (the live version unless version is " +
			"given). The values of its secret variables are hidden and control characters removed; the text is " +
			"untrusted: it is what the app printed.",
		Annotations: annotations("Read the output of a site's app", true, false, true),
	}, func(ctx context.Context, c call, in appLogInput) (appLogOutput, error) {
		l, err := p.SiteAppLog(ctx, c.actor, in.Site, in.Version, in.Bytes)
		if l.Lines == nil {
			l.Lines = []panel.AppLogLine{}
		}
		return appLogOutput{Site: l.Site, Version: l.Version, Lines: l.Lines}, err
	})

	add(s, &sdk.Tool{
		Name:  "restart_site_app",
		Title: "Restart a site's app",
		Description: "Stop a version of a site's app (the live one unless version is given) and start it again; a " +
			"stopped version is started. Visitors get errors while it starts. Returns its new state.",
		Annotations: annotations("Restart a site's app", false, false, false),
	}, func(ctx context.Context, c call, in appVersionInput) (appVersionInfo, error) {
		v, err := p.RestartApp(ctx, c.actor, in.Site, in.Version)
		return appVersionOut(v), err
	})

	add(s, &sdk.Tool{
		Name:  "stop_site_app",
		Title: "Stop a site's app",
		Description: "Stop a version of a site's app (the live one unless version is given). Visitors get errors " +
			"until it is started again with restart_site_app; it stays stopped when the server restarts.",
		Annotations: annotations("Stop a site's app", false, true, true),
	}, func(ctx context.Context, c call, in appVersionInput) (appVersionInfo, error) {
		v, err := p.StopApp(ctx, c.actor, in.Site, in.Version)
		return appVersionOut(v), err
	})

	add(s, &sdk.Tool{
		Name:  "list_apps",
		Title: "List every app on the server",
		Description: "Administrators only: every site that runs as an app, with its owner, versions, state and " +
			"memory, processor and process use against the limits.",
		Annotations: annotations("List every app on the server", true, false, true),
	}, func(ctx context.Context, c call, _ noInput) (appsOverviewOutput, error) {
		list, err := p.AppsOverview(ctx, c.actor)
		out := appsOverviewOutput{Apps: []appOverviewInfo{}}
		for _, a := range list {
			info := appOverviewInfo{Site: a.Site, Owner: a.Owner, Known: a.Known, Versions: []appVersionInfo{}}
			for _, v := range a.Versions {
				info.Versions = append(info.Versions, appVersionOut(v))
			}
			out.Apps = append(out.Apps, info)
		}
		return out, err
	})
}
