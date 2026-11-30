package panel

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// crashNext makes the next start of site's live version with new settings
// crash.
func crashNext(t *testing.T, svc *Service, f *fakeRunner, site string) {
	t.Helper()
	row, err := svc.store.AppEnv(context.Background(), site)
	if err != nil {
		t.Fatal(err)
	}
	cur := svc.deploys.Current(site)
	f.mu.Lock()
	f.behave[appInstanceName(cur, row.Runs+1)] = "crash"
	f.mu.Unlock()
}

// shopApp makes a second app site "shop" with a live version.
func shopApp(t *testing.T, svc *Service) {
	t.Helper()
	ctx := context.Background()
	if _, err := svc.CreateAppSite(ctx, admin, "shop", []string{"shop.example.com"}, AppSettings{HealthTimeoutSeconds: 5}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.BuildSite(ctx, admin, BuildRequest{Site: "shop", Tree: source(), Settings: settings, Live: true})
	if err != nil || res.AppImage == nil {
		t.Fatalf("shop: %+v %v", res, err)
	}
}

func linkedSites(t *testing.T, svc *Service, db string) []string {
	t.Helper()
	l, err := svc.store.DatabaseLinksOf(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range l[db] {
		out = append(out, x.Site)
	}
	slices.Sort(out)
	return out
}

// Turning MongoDB's exposure on changes the URL its apps connect with;
// when one of them does not start with it, everything goes back: the
// database runs as before and the apps that switched run with the old
// URL again.
func TestExposeTakenBackWhenAnAppCannotFollow(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	if _, err := svc.CreateDatabase(ctx, admin, DatabaseInput{Name: "mg", Engine: "mongodb"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	svc.dbWork.waitCreated(wctx, "mg")
	cancel()
	// The test's web server serves no panel domain.
	svc.opts.PanelDomain = ""
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	shopApp(t, svc)
	for _, site := range []string{"acme", "shop"} {
		if _, err := svc.LinkDatabase(ctx, admin, "mg", site, map[string]string{"MONGO_URL": "url"}); err != nil {
			t.Fatal(err)
		}
	}
	shopBefore, _ := svc.appLiveInstance(ctx, "shop")
	crashNext(t, svc, r.fakeRunner, "shop")

	_, err := svc.ExposeDatabase(ctx, admin, "mg", ExposeRequest{Enabled: true})
	if KindOf(err) != Conflict || !strings.Contains(err.Error(), "the app shop could not start with the new connection (it ended") || !strings.Contains(err.Error(), "closed to the outside as before") {
		t.Fatalf("expose: %v", err)
	}
	d, _ := svc.store.Database(ctx, "mg")
	if d.PublicPort != 0 {
		t.Errorf("still exposed: %d", d.PublicPort)
	}
	if sp := r.spec("mg", d.Version); sp.Public != nil {
		t.Error("the database runs exposed")
	}
	for _, site := range []string{"acme", "shop"} {
		if u := liveSpec(t, svc, r.dbRunner, site).Secrets["MONGO_URL"]; strings.Contains(u, "tls=") {
			t.Errorf("%s connects with TLS: %q", site, u)
		}
	}
	if now, _ := svc.appLiveInstance(ctx, "shop"); now != shopBefore || !r.running("shop", shopBefore) {
		t.Errorf("shop: %s → %s", shopBefore, now)
	}
	got, err := svc.Database(ctx, admin, "mg")
	if err != nil || got.Connection.Outside != nil {
		t.Errorf("shown: %+v %v", got.Connection, err)
	}
	// Once the app can follow, it works.
	if got, err := svc.ExposeDatabase(ctx, admin, "mg", ExposeRequest{Enabled: true}); err != nil || got.Connection.Outside == nil {
		t.Fatalf("again: %v", err)
	}
	if u := liveSpec(t, svc, r.dbRunner, "shop").Secrets["MONGO_URL"]; !strings.Contains(u, "tls=true") {
		t.Errorf("shop not switched: %q", u)
	}
}

// An app's link moves to another database in one restart; the old one is
// kept, and only databases of the same engine are offered.
func TestSwitchDatabase(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "old-db")
	nd := createDB(t, svc, admin, "new-db")
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"DATABASE_URL": "url", "PGPASSWORD": "password"}
	if _, err := svc.LinkDatabase(ctx, admin, "old-db", "acme", vars); err != nil {
		t.Fatal(err)
	}
	// Linking a second database with the same variables says what to do.
	if _, err := svc.LinkDatabase(ctx, admin, "new-db", "acme", nil); KindOf(err) != Conflict || !strings.Contains(err.Error(), "switch") {
		t.Errorf("second link: %v", err)
	}
	if _, err := svc.SwitchDatabase(ctx, admin, "new-db", "acme", "new-db", nil); KindOf(err) != Invalid {
		t.Errorf("to itself: %v", err)
	}
	if _, err := svc.SwitchDatabase(ctx, admin, "new-db", "acme", "nope", nil); KindOf(err) != NotFound {
		t.Errorf("from an unknown one: %v", err)
	}
	got, err := svc.SwitchDatabase(ctx, admin, "new-db", "acme", "old-db", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Links) != 1 || got.Links[0].Site != "acme" || got.Links[0].Vars["PGPASSWORD"] != "password" {
		t.Fatalf("links %+v", got.Links)
	}
	if l := linkedSites(t, svc, "old-db"); len(l) != 0 {
		t.Errorf("old link kept: %v", l)
	}
	sp := liveSpec(t, svc, r, "acme")
	if !slices.Equal(sp.Uses, []string{"new-db"}) || sp.Secrets["PGPASSWORD"] != nd.Password || !strings.Contains(sp.Secrets["DATABASE_URL"], "new-db") {
		t.Errorf("spec %+v", sp.Uses)
	}
	if _, err := svc.Database(ctx, admin, "old-db"); err != nil {
		t.Errorf("old database: %v", err)
	}
	// Another engine is refused.
	if _, err := svc.CreateDatabase(ctx, admin, DatabaseInput{Name: "mg", Engine: "mongodb"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	svc.dbWork.waitCreated(wctx, "mg")
	cancel()
	if _, err := svc.SwitchDatabase(ctx, admin, "mg", "acme", "new-db", nil); KindOf(err) != Invalid {
		t.Errorf("other engine: %v", err)
	}
	// When the app does not start with the new one, the link stays.
	crashNext(t, svc, r.fakeRunner, "acme")
	if _, err := svc.SwitchDatabase(ctx, admin, "old-db", "acme", "new-db", nil); KindOf(err) != Conflict {
		t.Errorf("crash: %v", err)
	}
	if l := linkedSites(t, svc, "new-db"); !slices.Equal(l, []string{"acme"}) {
		t.Errorf("after a failed switch: %v", l)
	}
}

// An app that does not start without its database keeps it unless the
// request confirms that it is stopped; then the link goes, the app is
// stopped and nothing runs with the password any more. Deleting the
// database works the same way.
func TestUnlinkAnAppThatNeedsIt(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	d := createDB(t, svc, admin, "pg")
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LinkDatabase(ctx, admin, "pg", "acme", nil); err != nil {
		t.Fatal(err)
	}
	before, _ := svc.appLiveInstance(ctx, "acme")
	crashNext(t, svc, r.fakeRunner, "acme")
	_, err := svc.UnlinkDatabase(ctx, admin, "pg", "acme", UnlinkInput{})
	var pe *Error
	if !asError(err, &pe) || pe.Code != DatabaseCodeAppNeedsIt || !strings.Contains(err.Error(), "so it stays linked") {
		t.Fatalf("without confirming: %v", err)
	}
	if l := linkedSites(t, svc, "pg"); len(l) != 1 || !r.running("acme", before) {
		t.Fatalf("changed: %v", l)
	}
	// Deleting it stops the same way.
	crashNext(t, svc, r.fakeRunner, "acme")
	err = svc.DeleteDatabase(ctx, admin, "pg", DeleteDatabaseInput{DeleteData: true, Unlink: true})
	if !asError(err, &pe) || pe.Code != DatabaseCodeAppNeedsIt || !strings.Contains(err.Error(), "the database was not deleted") {
		t.Fatalf("delete: %v", err)
	}
	if _, err := svc.Database(ctx, admin, "pg"); err != nil {
		t.Fatal(err)
	}

	crashNext(t, svc, r.fakeRunner, "acme")
	got, err := svc.UnlinkDatabase(ctx, admin, "pg", "acme", UnlinkInput{StopApp: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Links) != 0 || len(got.Problems) != 1 || !strings.Contains(got.Problems[0], "The app acme did not start without the database and was stopped") {
		t.Fatalf("unlinked: %+v %v", got.Links, got.Problems)
	}
	if strings.Contains(got.Problems[0], d.Password) {
		t.Error("the problem holds the password")
	}
	now, _ := svc.appLiveInstance(ctx, "acme")
	if now == before {
		t.Fatal("the live version still runs as before")
	}
	r.fakeRunner.mu.Lock()
	in := r.fakeRunner.instances["acme/"+now]
	_, old := r.fakeRunner.instances["acme/"+before]
	r.fakeRunner.mu.Unlock()
	if in == nil || in.Desired != apps.DesiredStopped {
		t.Errorf("not stopped: %+v", in)
	}
	if old {
		t.Error("the copy with the password still exists")
	}
	if sp := r.spec("acme", now); len(sp.Uses) != 0 || sp.Secrets["DATABASE_URL"] != "" {
		t.Errorf("stopped copy runs with the database: %+v", sp.Uses)
	}
	row, _ := svc.store.AppEnv(ctx, "acme")
	if len(row.Links) != 0 {
		t.Errorf("stored links %+v", row.Links)
	}
	acts, _ := svc.store.Activities(ctx, 50)
	if !slices.ContainsFunc(acts, func(a store.Activity) bool { return a.Action == "database.unlink" }) {
		t.Error("no activity entry")
	}
	// Linked again, it starts with the database.
	if _, err := svc.RestartApp(ctx, admin, "acme", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LinkDatabase(ctx, admin, "pg", "acme", nil); err != nil {
		t.Fatal(err)
	}
	// And deleting with the confirmation goes through.
	crashNext(t, svc, r.fakeRunner, "acme")
	if err := svc.DeleteDatabase(ctx, admin, "pg", DeleteDatabaseInput{DeleteData: true, Unlink: true, StopApps: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Database(ctx, admin, "pg"); KindOf(err) != NotFound {
		t.Errorf("still there: %v", err)
	}
}

// Deleting a site can take the databases only it uses along.
func TestDeleteSiteWithDatabases(t *testing.T) {
	svc, _ := dbService(t)
	ctx := context.Background()
	addUser(t, svc, "bob", store.RoleMember)
	createDB(t, svc, admin, "own-db")
	createDB(t, svc, admin, "shared-db")
	createDB(t, svc, admin, "other-db")
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	shopApp(t, svc)
	for _, l := range [][2]string{{"own-db", "acme"}, {"shared-db", "acme"}, {"shared-db", "shop"}} {
		if _, err := svc.LinkDatabase(ctx, admin, l[0], l[1], map[string]string{"URL_" + strings.ToUpper(strings.ReplaceAll(l[0], "-", "_")): "url"}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := svc.SiteDatabases(ctx, admin, "acme")
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	slices.SortFunc(list, func(a, b SiteDatabase) int { return strings.Compare(a.Name, b.Name) })
	if !list[0].Only || !list[0].CanDelete || list[1].Only || list[1].CanDelete || list[0].EngineLabel != "PostgreSQL" {
		t.Errorf("list %+v", list)
	}
	if _, err := svc.SiteDatabases(ctx, bob, "acme"); KindOf(err) != NotFound {
		t.Errorf("bob: %v", err)
	}
	for _, c := range []struct {
		in   DeleteSiteInput
		kind Kind
	}{
		{DeleteSiteInput{Databases: []string{"own-db"}}, Invalid},
		{DeleteSiteInput{Databases: []string{"shared-db"}, DeleteData: true}, Conflict},
		{DeleteSiteInput{Databases: []string{"other-db"}, DeleteData: true}, NotFound},
	} {
		if err := svc.DeleteSiteWith(ctx, admin, "acme", c.in); KindOf(err) != c.kind {
			t.Errorf("%+v: %v", c.in, err)
		}
	}
	if _, err := svc.Site(ctx, admin, "acme"); err != nil {
		t.Fatalf("the site went: %v", err)
	}
	if err := svc.DeleteSiteWith(ctx, admin, "acme", DeleteSiteInput{Databases: []string{"own-db"}, DeleteData: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Site(ctx, admin, "acme"); KindOf(err) != NotFound {
		t.Errorf("site: %v", err)
	}
	if _, err := svc.Database(ctx, admin, "own-db"); KindOf(err) != NotFound {
		t.Errorf("own-db: %v", err)
	}
	if l := linkedSites(t, svc, "shared-db"); !slices.Equal(l, []string{"shop"}) {
		t.Errorf("shared-db links %v", l)
	}
}

// A change an app does not start with does not promise that it keeps
// running when it did not run before either.
func TestChangeOfAnAppThatDoesNotRun(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	live, _ := svc.appLiveInstance(ctx, "acme")
	r.fakeRunner.mu.Lock()
	in := r.fakeRunner.instances["acme/"+live]
	in.State, in.Upstream, in.Message = apps.StateCrashLoop, "", "it ended with exit code 1"
	r.fakeRunner.mu.Unlock()
	crashNext(t, svc, r.fakeRunner, "acme")
	_, err := svc.LinkDatabase(ctx, admin, "pg", "acme", nil)
	if KindOf(err) != Conflict || strings.Contains(err.Error(), "keeps running") || !strings.Contains(err.Error(), "did not before either") {
		t.Fatalf("%v", err)
	}
}

// mongoWithApps makes the MongoDB database "mg" owned by owner, linked to
// the apps acme and shop (both admin's).
func mongoWithApps(t *testing.T, svc *Service, owner Actor) {
	t.Helper()
	ctx := context.Background()
	if _, err := svc.CreateDatabase(ctx, owner, DatabaseInput{Name: "mg", Engine: "mongodb"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	svc.dbWork.waitCreated(wctx, "mg")
	cancel()
	svc.opts.PanelDomain = ""
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	shopApp(t, svc)
	for _, site := range []string{"acme", "shop"} {
		if _, err := svc.LinkDatabase(ctx, admin, "mg", site, map[string]string{"MONGO_URL": "url"}); err != nil {
			t.Fatal(err)
		}
	}
}

// Taking an exposure back leaves a database being restored alone, and
// one whose exposure was changed again meanwhile.
func TestUndoExposeOnlyWhatItDid(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	mongoWithApps(t, svc, admin)
	if _, err := svc.ExposeDatabase(ctx, admin, "mg", ExposeRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	stored, _ := svc.store.Database(ctx, "mg")
	if stored.PublicPort == 0 {
		t.Fatal("not exposed")
	}
	closed := store.DatabasePublic{}

	svc.siteJobs.start(databaseRestoreJob("mg"))
	_, err := svc.undoExpose(ctx, r, stored, closed, nil)
	svc.siteJobs.done(databaseRestoreJob("mg"))
	if KindOf(err) != Conflict || !strings.Contains(err.Error(), "restored from a backup") {
		t.Fatalf("restore: %v", err)
	}
	if d, _ := svc.store.Database(ctx, "mg"); d.PublicPort != stored.PublicPort {
		t.Error("taken back during a restore")
	}

	// What this call stored is no longer what is stored.
	mine := stored
	mine.PublicPort++
	if _, err := svc.undoExpose(ctx, r, mine, closed, nil); KindOf(err) != Conflict || !strings.Contains(err.Error(), "changed again meanwhile") {
		t.Fatalf("changed: %v", err)
	}
	if d, _ := svc.store.Database(ctx, "mg"); d.PublicPort != stored.PublicPort {
		t.Error("another change was overwritten")
	}

	// What it stored itself goes back, and the apps start again with the
	// old connection; one that does not is named to restart.
	crashNext(t, svc, r.fakeRunner, "shop")
	restart, err := svc.undoExpose(ctx, r, stored, closed, []string{"acme", "shop"})
	if err != nil || !slices.Equal(restart, []string{"shop"}) {
		t.Fatalf("undo: %v %v", restart, err)
	}
	if d, _ := svc.store.Database(ctx, "mg"); d.PublicPort != 0 {
		t.Error("still exposed")
	}
}

// When an app cannot follow the exposure and is not the person's, the
// error neither names it nor shows what it printed; when only starting an
// app again with the old connection fails, the error says to restart it
// and not that the change could not be taken back.
func TestExposeFailureOfAnotherOnesApp(t *testing.T) {
	svc, r := exposeService(t)
	ctx := context.Background()
	addUser(t, svc, "bob", store.RoleMember)
	mongoWithApps(t, svc, bob)
	crashNext(t, svc, r.fakeRunner, "shop")
	_, err := svc.ExposeDatabase(ctx, bob, "mg", ExposeRequest{Enabled: true})
	if KindOf(err) != Conflict || !strings.HasPrefix(err.Error(), "another app could not start with the new connection, so the database stays closed") {
		t.Fatalf("bob: %v", err)
	}
	if strings.Contains(err.Error(), "shop") || strings.Contains(err.Error(), "acme") || strings.Contains(err.Error(), "ended") {
		t.Errorf("names another's app: %v", err)
	}

	// acme switches, shop fails, and acme then fails to switch back.
	row, _ := svc.store.AppEnv(ctx, "acme")
	cur := svc.deploys.Current("acme")
	r.fakeRunner.mu.Lock()
	r.fakeRunner.behave[appInstanceName(cur, row.Runs+2)] = "crash"
	r.fakeRunner.mu.Unlock()
	crashNext(t, svc, r.fakeRunner, "shop")
	_, err = svc.ExposeDatabase(ctx, admin, "mg", ExposeRequest{Enabled: true})
	if KindOf(err) != Conflict || !strings.Contains(err.Error(), "the app shop could not start with the new connection (") ||
		!strings.Contains(err.Error(), "stays closed to the outside as before; restart acme: it did not start again") ||
		strings.Contains(err.Error(), "could not be taken back") {
		t.Fatalf("admin: %v", err)
	}
	if d, _ := svc.store.Database(ctx, "mg"); d.PublicPort != 0 {
		t.Error("still exposed")
	}
}

// Deleting a database finds out which linked apps need it before it
// unlinks any: an app that runs without it keeps its link when another
// one refuses.
func TestDeleteDatabaseChecksEveryAppFirst(t *testing.T) {
	svc, r := dbService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "pg")
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	shopApp(t, svc)
	for _, site := range []string{"acme", "shop"} {
		if _, err := svc.LinkDatabase(ctx, admin, "pg", site, map[string]string{"URL": "url"}); err != nil {
			t.Fatal(err)
		}
	}
	acmeBefore, _ := svc.appLiveInstance(ctx, "acme")
	crashNext(t, svc, r.fakeRunner, "shop")
	err := svc.DeleteDatabase(ctx, admin, "pg", DeleteDatabaseInput{DeleteData: true, Unlink: true})
	if CodeOf(err) != DatabaseCodeAppNeedsIt || !strings.HasPrefix(err.Error(), "the app shop (it ended") ||
		!strings.Contains(err.Error(), "so nothing was unlinked and the database was not deleted") {
		t.Fatalf("%v", err)
	}
	if l := linkedSites(t, svc, "pg"); !slices.Equal(l, []string{"acme", "shop"}) {
		t.Errorf("links %v", l)
	}
	if now, _ := svc.appLiveInstance(ctx, "acme"); now != acmeBefore || !r.running("acme", acmeBefore) {
		t.Errorf("acme was changed: %s → %s", acmeBefore, now)
	}
	if row, _ := svc.store.AppEnv(ctx, "acme"); len(row.Links) != 1 {
		t.Errorf("acme's stored links %+v", row.Links)
	}
	acts, _ := svc.store.Activities(ctx, 50)
	if slices.ContainsFunc(acts, func(a store.Activity) bool {
		return a.Action == "database.unlink" || strings.HasSuffix(a.Action, "-failed")
	}) {
		t.Error("the check left activity entries")
	}
	// Once nothing needs it, it goes.
	if err := svc.DeleteDatabase(ctx, admin, "pg", DeleteDatabaseInput{DeleteData: true, Unlink: true}); err != nil {
		t.Fatal(err)
	}
}

// Deleting a site with a database that cannot go once the site is gone
// says that the site was deleted and which database was kept.
func TestDeleteSiteWithADatabaseThatStays(t *testing.T) {
	svc, _ := dbService(t)
	ctx := context.Background()
	createDB(t, svc, admin, "own-db")
	if _, err := buildApp(t, svc, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LinkDatabase(ctx, admin, "own-db", "acme", nil); err != nil {
		t.Fatal(err)
	}
	// A restore of the database runs: it cannot be deleted meanwhile.
	svc.siteJobs.start(databaseRestoreJob("own-db"))
	defer svc.siteJobs.done(databaseRestoreJob("own-db"))
	err := svc.DeleteSiteWith(ctx, admin, "acme", DeleteSiteInput{Databases: []string{"own-db"}, DeleteData: true})
	if CodeOf(err) != CodeSiteDeleted || !strings.HasPrefix(err.Error(), "the site was deleted, but the database own-db (") ||
		!strings.Contains(err.Error(), "was kept") {
		t.Fatalf("%v", err)
	}
	if _, err := svc.Site(ctx, admin, "acme"); KindOf(err) != NotFound {
		t.Errorf("site: %v", err)
	}
	if _, err := svc.Database(ctx, admin, "own-db"); err != nil {
		t.Errorf("database: %v", err)
	}
}
