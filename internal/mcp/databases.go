package mcp

import (
	"context"
	"fmt"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Databases (#241): PostgreSQL databases that run next to the apps and are
// linked to app sites. The password is in the answers of create_database
// and reset_database_password only.

type databaseInput struct {
	Database string `json:"database" jsonschema:"database name as shown by list_databases"`
}

type databasesOutput struct {
	Databases []panel.Database       `json:"databases"`
	Engines   []panel.DatabaseEngine `json:"engines" jsonschema:"what can be created"`
	Offered   bool                   `json:"offered" jsonschema:"false: this server cannot run databases now (it runs no apps)"`
}

type createDatabaseInput struct {
	Name   string `json:"name" jsonschema:"lower-case letters, digits and -; sites and databases share their names"`
	Engine string `json:"engine,omitempty" jsonschema:"postgres (the default) or mongodb (on Intel/AMD servers it needs a processor with AVX, which most made since about 2011 have; otherwise it does not start)"`
	Major  string `json:"major,omitempty" jsonschema:"major version, default the newest (see list_databases engines)"`
	DataMB int64  `json:"data_mb,omitempty" jsonschema:"how much data it may keep in MB; default the server's default, above it administrators only"`
}

type deleteDatabaseInput struct {
	Database    string `json:"database" jsonschema:"database name as shown by list_databases"`
	ConfirmName string `json:"confirm_name" jsonschema:"the database name again, to confirm"`
	DeleteData  bool   `json:"delete_data" jsonschema:"must be true: its data is deleted"`
	Unlink      bool   `json:"unlink,omitempty" jsonschema:"true unlinks the apps linked to it first (they start again without it); without it a database with links is not deleted"`
	StopApps    bool   `json:"stop_apps,omitempty" jsonschema:"true stops linked apps that do not start without it, so it can still be deleted; without it the database stays when one of them needs it"`
}

type deletedDatabaseOutput struct {
	Deleted string `json:"deleted"`
}

type linkDatabaseInput struct {
	Database string            `json:"database" jsonschema:"database name as shown by list_databases"`
	Site     string            `json:"site" jsonschema:"an app site"`
	Vars     map[string]string `json:"vars,omitempty" jsonschema:"variables of the app mapped to connection fields: url, host (the socket folder), port, user, password, database; default {\"DATABASE_URL\": \"url\"} (with replace: the variables of the old link)"`
	Replace  string            `json:"replace,omitempty" jsonschema:"a database of the same engine the site is linked to now: its link moves to this database in one restart (the old database and its data are kept)"`
}

type unlinkDatabaseInput struct {
	Database string `json:"database" jsonschema:"database name as shown by list_databases"`
	Site     string `json:"site" jsonschema:"an app site linked to it"`
	StopApp  bool   `json:"stop_app,omitempty" jsonschema:"true unlinks it even when the app does not start without it: the app is then stopped; without it such an app keeps its link"`
}

type exposeDatabaseInput struct {
	Database string   `json:"database" jsonschema:"database name as shown by list_databases"`
	Enabled  bool     `json:"enabled" jsonschema:"true makes it reachable from outside on a port of the server (with TLS), false closes it"`
	Allow    []string `json:"allow,omitempty" jsonschema:"networks that may connect, like 203.0.113.0/24 or a single address; empty (or 0.0.0.0/0 with ::/0) means everyone"`
}

func addDatabaseTools(s *sdk.Server, p *panel.Service) {
	add(s, &sdk.Tool{
		Name:  "list_databases",
		Title: "List databases",
		Description: "The databases you may see, with their state, whether they accept connections, their size, the app " +
			"sites linked to them and how apps on this server connect (without the password), and the engines that " +
			"can be created.",
		Annotations: annotations("List databases", true, false, true),
	}, func(ctx context.Context, c call, _ noInput) (databasesOutput, error) {
		l, err := p.Databases(ctx, c.actor)
		if l.Databases == nil {
			l.Databases = []panel.Database{}
		}
		return databasesOutput{Databases: l.Databases, Engines: l.Engines, Offered: l.Offered}, err
	})

	add(s, &sdk.Tool{
		Name:  "get_database",
		Title: "Show a database",
		Description: "One database: its state, whether it accepts connections, its size and limits, the app sites " +
			"linked to it with their variables, and how apps on this server connect (without the password).",
		Annotations: annotations("Show a database", true, false, true),
	}, func(ctx context.Context, c call, in databaseInput) (panel.Database, error) {
		return p.Database(ctx, c.actor, in.Database)
	})

	add(s, &sdk.Tool{
		Name:  "create_database",
		Title: "Create a database",
		Description: "Create a PostgreSQL or MongoDB database that runs on this server next to the apps. It takes a minute or two " +
			"until it accepts connections (state creating, then ready). The answer holds its password once: it is " +
			"never shown again (reset_database_password makes a new one). Link it to an app site with link_database.",
		Annotations: annotations("Create a database", false, false, false),
	}, func(ctx context.Context, c call, in createDatabaseInput) (panel.Database, error) {
		return p.CreateDatabase(ctx, c.actor, panel.DatabaseInput{Name: in.Name, Engine: in.Engine, Major: in.Major, DataMB: in.DataMB})
	})

	add(s, &sdk.Tool{
		Name:  "delete_database",
		Title: "Delete a database",
		Description: "Permanently delete a database and all its data; this cannot be undone. Only call it when the " +
			"user clearly asked for it, pass the name again as confirm_name and delete_data true; a database linked " +
			"to apps also needs unlink true (the apps start again without it). When an app does not start without it, " +
			"nothing is deleted unless stop_apps is true (that app is then stopped); ask the user first.",
		Annotations: annotations("Delete a database", false, true, false),
	}, func(ctx context.Context, c call, in deleteDatabaseInput) (deletedDatabaseOutput, error) {
		if in.ConfirmName != in.Database {
			return deletedDatabaseOutput{}, plainError(fmt.Sprintf("not deleted: confirm_name %q does not match database %q; repeat the exact name in confirm_name", in.ConfirmName, in.Database))
		}
		if err := p.DeleteDatabase(ctx, c.actor, in.Database, panel.DeleteDatabaseInput{DeleteData: in.DeleteData, Unlink: in.Unlink, StopApps: in.StopApps}); err != nil {
			return deletedDatabaseOutput{}, err
		}
		return deletedDatabaseOutput{Deleted: in.Database}, nil
	})

	add(s, &sdk.Tool{
		Name:  "link_database",
		Title: "Link a database to an app",
		Description: "Give an app site a database: the app starts again (without downtime) with the database's socket " +
			"folder and the chosen variables (default DATABASE_URL with the connection URL). Variables that hold the " +
			"password are secret. While linked, the site cannot set variables of those names itself. To move an app to " +
			"another database, pass the database it uses now as replace: its link moves in one restart.",
		Annotations: annotations("Link a database to an app", false, false, false),
	}, func(ctx context.Context, c call, in linkDatabaseInput) (panel.Database, error) {
		if in.Replace != "" {
			return p.SwitchDatabase(ctx, c.actor, in.Database, in.Site, in.Replace, in.Vars)
		}
		return p.LinkDatabase(ctx, c.actor, in.Database, in.Site, in.Vars)
	})

	add(s, &sdk.Tool{
		Name:  "unlink_database",
		Title: "Unlink a database from an app",
		Description: "Take a database away from an app site: the app starts again (without downtime) without it and its variables. " +
			"When the app does not start without it, the link stays unless stop_app is true (the app is then stopped until it " +
			"gets another database); ask the user before passing it.",
		Annotations: annotations("Unlink a database from an app", false, true, true),
	}, func(ctx context.Context, c call, in unlinkDatabaseInput) (panel.Database, error) {
		return p.UnlinkDatabase(ctx, c.actor, in.Database, in.Site, panel.UnlinkInput{StopApp: in.StopApp})
	})

	add(s, &sdk.Tool{
		Name:  "reset_database_password",
		Title: "Give a database a new password",
		Description: "Make a new password for a database: it is changed inside the database, and the linked apps start " +
			"again with it. The answer holds the new password once; problems lists apps that did not start with it.",
		Annotations: annotations("Give a database a new password", false, true, false),
	}, func(ctx context.Context, c call, in databaseInput) (panel.Database, error) {
		return p.ResetDatabasePassword(ctx, c.actor, in.Database)
	})

	add(s, &sdk.Tool{
		Name:  "expose_database",
		Title: "Reach a database from outside",
		Description: "Make a database reachable from outside this server, or close it again. It gets a port of the server, " +
			"every connection must use TLS, and only the allowed networks get through (empty: everyone, so prefer " +
			"naming them). The answer's connection.outside has the host, port, connection string (without the " +
			"password) and the certificate of the authority clients check the server against (save it as " +
			"ownpanel-ca.pem). Turning it on or off restarts the database for a few seconds; for MongoDB the linked " +
			"apps restart too. Changing only the networks does not restart anything. A firewall in front of the " +
			"server must open the port. Only call it when the user asked for it.",
		Annotations: annotations("Reach a database from outside", false, false, true),
	}, func(ctx context.Context, c call, in exposeDatabaseInput) (panel.Database, error) {
		return p.ExposeDatabase(ctx, c.actor, in.Database, panel.ExposeRequest{Enabled: in.Enabled, Allow: in.Allow})
	})
}
