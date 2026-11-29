package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Changing a site between files and app (#216): the same operation as
// PUT /api/sites/{name}/kind.

type siteKindInput struct {
	Site       string `json:"site" jsonschema:"site name as shown by list_sites"`
	Kind       string `json:"kind" jsonschema:"static (files) or app"`
	DeleteData bool   `json:"delete_data,omitempty" jsonschema:"required for app to static: confirms that the data the app keeps is deleted. Set it only when the user agreed to that"`
}

type siteKindOutput struct {
	Site       siteInfo `json:"site"`
	Build      *runInfo `json:"build,omitempty" jsonschema:"the build of the linked repository started when the site became an app; follow it with list_site_runs"`
	BuildError string   `json:"build_error,omitempty" jsonschema:"why no build was started when the site became an app; start one with start_site_build once that is solved"`
}

func addSiteKindTools(s *sdk.Server, p *panel.Service) {
	add(s, &sdk.Tool{
		Name:  "change_site_kind",
		Title: "Change a site between files and app",
		Description: "Change a site from files (static) to an app, or back. To app: needs a linked repository and a server that " +
			"runs apps; app settings start from the defaults and a build of the linked branch starts. The live version of files " +
			"keeps being served until the first version of the app answers its health check. To static: the app is stopped " +
			"and its stored data, settings and variables are deleted (delete_data must be true; ask the user first: the app's " +
			"Data tab in the web interface shows how much it keeps); the files that were live before go live (else the newest files, or none). Versions " +
			"of the other kind stay listed but can't be made live. Refused while a build of the site runs or a version is " +
			"being made live. Returns the site.",
		Annotations: annotations("Change a site between files and app", false, true, false),
	}, func(ctx context.Context, c call, in siteKindInput) (siteKindOutput, error) {
		res, err := p.ChangeSiteKind(ctx, c.actor, in.Site, panel.SiteKindInput{Kind: in.Kind, DeleteData: in.DeleteData})
		out := siteKindOutput{Site: siteView(res.Site), BuildError: res.BuildError}
		if res.Build != nil {
			r := runOutput(*res.Build)
			out.Build = &r
		}
		return out, err
	})
}
