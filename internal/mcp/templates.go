package mcp

import (
	"context"
	"time"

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
	Wait     int               `json:"wait_seconds,omitempty" jsonschema:"wait up to this many seconds (at most 180) for its databases to start and its first build to begin; 0 answers at once"`
}

type installOutput struct {
	panel.TemplateInstall
	// Install is how far it got when the answer was given (nil: finished,
	// or failed when Failed is set).
	Install *panel.TemplateInstallState `json:"install,omitempty"`
	// Next says how to follow it.
	Next string `json:"next"`
}

type templateInstallInput struct {
	Site string `json:"site" jsonschema:"name of the site being installed"`
	Wait int    `json:"wait_seconds,omitempty" jsonschema:"wait up to this many seconds (at most 180) for it to end; 0 answers at once"`
}

type templateInstallOutput struct {
	// Install is how far it got or why it failed; nil once it finished.
	Install *panel.TemplateInstallState `json:"install"`
	Next    string                      `json:"next"`
}

func installNext(st *panel.TemplateInstallState) string {
	switch {
	case st == nil:
		return "It is installed and its first build was started; get_site and list_site_runs show it until it goes live."
	case st.State == "failed":
		return "It failed and everything it created was removed: " + st.Message
	}
	return "Its databases are still starting (this can take some minutes the first time); call get_template_install " +
		"with wait_seconds to follow it. If a step fails, everything is removed again and get_template_install says why."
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
		Description: "Install a template as a new app site owned by you: the site and its databases are created and the " +
			"app's variables set (secrets generated); it answers then, while the databases start, are linked and the first " +
			"build starts (wait_seconds waits for that; get_template_install follows it). It goes live once it answers its " +
			"health check (get_site shows it). All or nothing: if a step fails, what was created is removed again and " +
			"get_template_install says why. Afterwards the site and databases are ordinary ones. Tell the user the readme's first steps.",
		Annotations: annotations("Install an app template", false, false, false),
	}, func(ctx context.Context, c call, in installTemplateInput) (installOutput, error) {
		got, err := p.InstallTemplate(ctx, c.actor, in.Template, panel.InstallRequest{Site: in.Site, Domain: in.Domain, Inputs: in.Inputs})
		if err != nil && got.Site.Name == "" {
			return installOutput{}, err
		}
		out := installOutput{TemplateInstall: got, Install: got.Site.Install}
		if in.Wait > 0 {
			st, werr := p.WaitTemplateInstall(ctx, c.actor, got.Site.Name, time.Duration(in.Wait)*time.Second)
			if werr != nil {
				return installOutput{}, werr
			}
			out.Install = st
		}
		out.Next = installNext(out.Install)
		return out, err
	})

	add(s, &sdk.Tool{
		Name:  "get_template_install",
		Title: "Follow a template install",
		Description: "How far the install of a template got (its step and the state of each database), or why it failed " +
			"(then everything it created was removed); none once it finished. wait_seconds waits for it to end.",
		Annotations: annotations("Follow a template install", true, false, true),
	}, func(ctx context.Context, c call, in templateInstallInput) (templateInstallOutput, error) {
		st, err := p.WaitTemplateInstall(ctx, c.actor, in.Site, time.Duration(in.Wait)*time.Second)
		if err != nil {
			return templateInstallOutput{}, err
		}
		return templateInstallOutput{Install: st, Next: installNext(st)}, nil
	})
}
