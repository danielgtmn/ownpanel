package panel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/store"
)

// Files of a site whose removal could not finish are removed by the next
// sync, and a new site of the same name never starts with them.
func TestDeletedSiteFilesNotInherited(t *testing.T) {
	ctx := context.Background()
	for _, syncFirst := range []bool{false, true} {
		svc, web, sitesDir := newService(t)
		bobU := addUser(t, svc, "bob", store.RoleMember)
		bobA := Actor{UserID: bobU.ID, Name: "bob", Via: ViaSession}
		if _, err := svc.SaveSite(ctx, admin, "private", []string{"private.example.org"}); err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{"v1", "v2"} {
			if _, err := svc.Publish(ctx, admin, "private", tarGz(t, map[string]string{"index.html": v})); err != nil {
				t.Fatal(err)
			}
		}
		web.setFail(errors.New("down"))
		wantKind(t, svc.DeleteSite(ctx, admin, "private"), NotSynced)
		web.setFail(nil)
		dir := filepath.Join(sitesDir, "private")
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("files removed while still served: %v", err)
		}
		if syncFirst {
			if err := svc.Sync(ctx, System); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("files of the deleted site left after a sync: %v", err)
			}
		}
		site, err := svc.SaveSite(ctx, bobA, "private", []string{"bob.example.org"})
		if err != nil {
			t.Fatal(err)
		}
		if site.Current != "" || len(site.Releases) != 0 {
			t.Fatalf("new site inherited releases: %+v", site)
		}
		if strings.Contains(web.last(), filepath.Join(dir, "current")) && !strings.Contains(web.last(), `"This site has no content yet.\n"`) {
			t.Fatalf("old files served: %s", web.last())
		}
	}
}
