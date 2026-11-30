package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// App templates (#243): ready-made apps installed in one step.

type templatesOutput struct {
	Templates []panel.AppTemplate `json:"templates"`
}

type installTemplateInput struct {
	Template string            `json:"template" jsonschema:"template id as shown by list_templates"`
	Site     string            `json:"site" jsonschema:"name of the new site: lower-case letters, digits and -; its databases are named <site>-<name>"`
	Domain   string            `json:"domain,omitempty" jsonschema:"the site's domain; required when the template has needs_domain"`
	Inputs   map[string]string `json:"inputs,omitempty" jsonschema:"values of the template's inputs by name (see list_templates); missing ones take their default"`
}

func addTemplateTools(s *sdk.Server, p *panel.Service) {
	add(s, &sdk.Tool{
		Name:  "list_templates",
		Title: "List app templates",
		Description: "Ready-made apps (web analytics, feed reader, automation, …) that install_template sets up in one step: " +
			"each with its image, the databases it creates, the inputs it asks for, whether it needs a domain, and a " +
			"readme with the first steps after installing (e.g. a default login to change).",
		Annotations: annotations("List app templates", true, false, true),
	}, func(ctx context.Context, c call, _ noInput) (templatesOutput, error) {
		l, err := p.Templates(ctx, c.actor)
		return templatesOutput{Templates: l}, err
	})

	add(s, &sdk.Tool{
		Name:  "install_template",
		Title: "Install an app template",
		Description: "Install a template as a new app site owned by you: its databases are created and linked, the " +
			"app's variables set (secrets generated), and the first build is started; it goes live once it answers its " +
			"health check (get_site shows it). All or nothing: if a step fails, what was created is removed again. " +
			"Afterwards the site and databases are ordinary ones. Tell the user the readme's first steps.",
		Annotations: annotations("Install an app template", false, false, false),
	}, func(ctx context.Context, c call, in installTemplateInput) (panel.TemplateInstall, error) {
		return p.InstallTemplate(ctx, c.actor, in.Template, panel.InstallRequest{Site: in.Site, Domain: in.Domain, Inputs: in.Inputs})
	})
}
