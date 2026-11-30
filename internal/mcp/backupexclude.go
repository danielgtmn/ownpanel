package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Leaving a site out of backups (#186): the same operation as
// PUT /api/sites/{name}/backup.

type siteBackupExcludedInput struct {
	Site     string `json:"site" jsonschema:"site name as shown by list_sites"`
	Excluded bool   `json:"excluded" jsonschema:"true leaves the site out of backups made from now on; false backs it up again from the next backup on"`
}

func addBackupExclusionTools(s *sdk.Server, p *panel.Service) {
	add(s, &sdk.Tool{
		Name:  "set_site_backup_excluded",
		Title: "Leave a site out of backups",
		Description: "Leave a site's versions out of every backup made from now on, or back them up again. While it is left out, " +
			"its versions can't be brought back from backups made from then on; backups made before keep what they hold. " +
			"Good for a site that is built again from its repository anyway. Only call it with excluded true when the user " +
			"asked for it. Useful only when backup_exclusion_offered of the site is true. Safe to repeat. Returns the site.",
		Annotations: annotations("Leave a site out of backups", false, true, true),
	}, func(ctx context.Context, c call, in siteBackupExcludedInput) (siteOutput, error) {
		site, err := p.SetSiteBackupExcluded(ctx, c.actor, in.Site, in.Excluded)
		return siteOutput{siteView(site)}, err
	})
}
