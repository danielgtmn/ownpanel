package panel

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/appimage/appimagetest"
	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/build/buildtest"
)

// imageApps is an app service that takes images.
type imageApps struct {
	loads  []string
	refuse *apps.Error
}

func (f *imageApps) Status(context.Context) (apps.Status, error) {
	return apps.Status{Available: true}, nil
}

func (f *imageApps) LoadImage(_ context.Context, app, version string, r io.Reader) (apps.Image, error) {
	if f.refuse != nil {
		io.Copy(io.Discard, r)
		return apps.Image{}, f.refuse
	}
	info, err := appimage.Copy(io.Discard, r, appimage.Limits{MaxBytes: apps.MaxImageArchiveBytes, MaxLayers: apps.MaxImageLayers})
	if err != nil {
		return apps.Image{}, &apps.Error{Status: http.StatusBadRequest, Message: err.Error()}
	}
	f.loads = append(f.loads, app+"/"+version)
	return apps.Image{ID: info.ID, Bytes: info.Bytes, Kept: []string{app + "/" + version}}, nil
}

func TestBuildAppImage(t *testing.T) {
	svc, fake, runs, sites := newBuildService(t)
	ctx := context.Background()
	archive, id := appimagetest.Archive(appimagetest.Image{Ports: []int{8080}})
	fake.Result = func(spec build.Spec) buildtest.Result {
		return buildtest.Result{Image: archive, ImageID: id, Recipe: build.PresetAstro, Log: "built\n"}
	}
	r := req("run-app", false)
	r.App = &AppBuild{Version: "20261128-acme"}

	// Without an app service: refused before anything is built.
	if _, err := svc.BuildSite(ctx, admin, r); KindOf(err) != Unavailable {
		t.Fatalf("without apps: %v", err)
	}
	if len(fake.Specs()) != 0 {
		t.Fatal("built without an app service")
	}

	sink := &imageApps{}
	svc.apps = sink
	r.Tree = source()
	res, err := svc.BuildSite(ctx, admin, r)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != RunSucceeded || res.AppImage == nil || res.AppImage.ID != id || res.AppImage.Version != "20261128-acme" || res.Publication != nil {
		t.Fatalf("%+v", res)
	}
	specs := fake.Specs()
	if s := specs[len(specs)-1]; s.Kind != build.KindImage || s.Command != "" || s.Output != "" || s.Image != "node-24" {
		t.Errorf("spec %+v", s)
	}
	if len(sink.loads) != 1 || sink.loads[0] != "blog/20261128-acme" {
		t.Errorf("loads %v", sink.loads)
	}
	// The site's files are untouched: an app build makes no version of files.
	noPartialVersion(t, svc, sites)
	if last := runs.last("run-app"); last.Status != RunSucceeded {
		t.Errorf("run %+v", last)
	}

	// The app service refuses (its share is full): the build failed.
	sink.refuse = &apps.Error{Status: http.StatusInsufficientStorage, Message: "the images of the versions of blog would take too much"}
	r.Tree = source()
	res, err = svc.BuildSite(ctx, admin, r)
	if KindOf(err) != Invalid || res.Status != RunFailed || res.Reason != build.ReasonImage {
		t.Errorf("refused: %+v %v", res, err)
	}

	// Untrusted sources (pull requests from forks) are not built as apps.
	r.App = &AppBuild{Version: "pr-7"}
	r.Untrusted = true
	if _, err := svc.BuildSite(ctx, admin, r); KindOf(err) != Invalid {
		t.Errorf("untrusted: %v", err)
	}
	r.Untrusted = false

	// A bad version name.
	r.App = &AppBuild{Version: "../x"}
	if _, err := svc.BuildSite(ctx, admin, r); KindOf(err) != Invalid {
		t.Errorf("bad version: %v", err)
	}
}
