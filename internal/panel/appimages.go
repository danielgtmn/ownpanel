package panel

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/danielgtmn/ownpanel/internal/appimage"
	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/build"
)

// App images (#142). A build of a site that runs as an app (#143) makes a
// container image instead of a folder of files; when it succeeds, the
// panel hands the image from the build service to the app service
// (appimage.HandOver), which keeps it for the version named in AppBuild.
// Nothing calls this yet: sites cannot be apps until #143, so there is no
// way to ask for it through the API, MCP or the web interface.

// AppBuild asks BuildSite for an app image instead of files.
type AppBuild struct {
	// Version is the name the app service keeps the image under
	// (apps.ValidVersion); the caller removes it with the version
	// (apps.Client.Remove).
	Version string
	// Preset is used when the source has no Dockerfile (build.Presets, ""
	// to recognise the framework).
	Preset string
	// Dockerfile is the path of the Dockerfile chosen for the app
	// (build.Spec.Dockerfile, "" to look for one).
	Dockerfile string
	// record: the build is a new version of an app site (#143), recorded
	// as one after the hand-over and, with BuildRequest.Live, made live.
	record bool
}

// AppImage is the image a successful app build handed to the app service.
type AppImage struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	// Bytes is its size in the app service; Ports the ports it declares.
	Bytes int64 `json:"bytes"`
	Ports []int `json:"ports,omitempty"`
	// Recipe is build.RecipeDockerfile, build.RecipeImage or the preset
	// it was built with.
	Recipe string `json:"recipe"`
	// From and FromDigest: the ready-made image it was fetched from and
	// the digest the registry gave for it (#238).
	From       string `json:"from,omitempty"`
	FromDigest string `json:"from_digest,omitempty"`
}

// appImageServices returns the two services in the roles the hand-over
// needs, or why it cannot happen.
func (s *Service) appImageServices() (appimage.BuildSource, appimage.ImageSink, error) {
	src, ok := s.builds.(appimage.BuildSource)
	if !ok {
		return nil, nil, errorf(Unavailable, "the build service of this panel cannot build app images")
	}
	if s.apps == nil {
		return nil, nil, errorf(Unavailable, "apps are not set up on this server")
	}
	sink, ok := s.apps.(appimage.ImageSink)
	if !ok {
		return nil, nil, errorf(Unavailable, "the app service of this panel cannot receive images")
	}
	return src, sink, nil
}

// handOver gives the image of a successful app build to the app service.
// The site is looked up again: it may have been deleted, or the actor's
// access changed, while the build ran.
func (r *buildRun) handOver(ctx context.Context) (BuildResult, error) {
	if _, err := r.s.visibleSite(ctx, r.a, r.spec.Site); err != nil {
		res, _ := r.fail(build.ReasonImage, "the site can no longer be published to")
		return res, err
	}
	src, sink, err := r.s.appImageServices()
	if err != nil {
		res, _ := r.fail(build.ReasonImage, "the image cannot be handed to the app service")
		return res, err
	}
	if r.req.App.record {
		defer r.s.appInFlight(r.spec.Site, r.req.App.Version)()
		if b, err := src.Get(ctx, r.spec.ID); err == nil {
			r.s.makeRoomForImage(ctx, r.spec.Site, b.ImageArchiveBytes)
		}
	}
	img, err := appimage.HandOver(ctx, src, sink, r.spec.ID, r.spec.Site, r.req.App.Version)
	if err != nil {
		if ctx.Err() != nil {
			return r.end(RunCancelled, "", "cancelled", errorf(Conflict, "the build was cancelled"))
		}
		var ae *apps.Error
		switch {
		case errors.As(err, &ae) && (ae.Status == http.StatusInsufficientStorage || ae.Status == http.StatusBadRequest || ae.Status == http.StatusRequestEntityTooLarge):
			return r.fail(build.ReasonImage, "the app service did not take the image: "+cleanDetail(ae.Message))
		case errors.As(err, &ae) && ae.Status == http.StatusServiceUnavailable:
			return r.fail(build.ReasonImage, "apps are unavailable on this server: "+cleanDetail(ae.Message))
		}
		slog.Error("handing an app image over failed", "site", r.spec.Site, "build", r.spec.ID, "err", err)
		return r.fail(build.ReasonInternal, "the image could not be handed to the app service")
	}
	b, _ := src.Get(ctx, r.spec.ID)
	ai := &AppImage{ID: img.ID, Version: r.req.App.Version, Bytes: img.Bytes, Ports: b.ImagePorts, Recipe: b.Recipe,
		From: r.spec.From, FromDigest: b.FromDigest}
	if r.req.App.record {
		return r.addAppVersion(ctx, ai)
	}
	res, _ := r.end(RunSucceeded, "", "", nil)
	res.AppImage = ai
	return res, nil
}

// addAppVersion records the image of an app site's build as a new version
// and, for a live build, makes it live (makeAppLive). A version that does
// not become healthy stays as a version that is not live; the run fails
// and says why.
func (r *buildRun) addAppVersion(ctx context.Context, ai *AppImage) (BuildResult, error) {
	site, ver := r.spec.Site, ai.Version
	if err := r.s.appVersionAdded(ctx, site, ver, r.req.Tag, *ai); err != nil {
		if r.s.appRunner() != nil {
			_ = r.s.appRunner().Remove(context.WithoutCancel(ctx), site, ver)
		}
		if errors.Is(err, errServesFiles) {
			// The site became a site of files while it was built (#216).
			return r.fail(build.ReasonImage, "the site serves files now, so the new version of the app was not kept")
		}
		slog.Error("recording an app version", "site", site, "version", ver, "err", err)
		return r.fail(build.ReasonInternal, "the new version could not be recorded")
	}
	r.s.record(ctx, r.a, "site.build-publish-not-live", site, ver)
	r.update.Release = ver
	if r.req.Live {
		st, err := r.s.store.Site(ctx, site)
		if err == nil {
			err = r.s.makeAppLive(ctx, r.a, st, ver)
		}
		if err != nil {
			res, _ := r.end(RunFailed, CodeAppUnhealthy, "built as version "+ver+", but it did not go live: "+errorMessage(err), nil)
			res.AppImage = ai
			return res, &Error{Kind: Invalid, Code: CodeBuildFailed, Msg: "the build did not go live: " + errorMessage(err), Err: err}
		}
		r.update.Live = true
	} else if r.s.previewsServed() {
		_ = r.s.syncSaved(ctx)
	}
	res, _ := r.end(RunSucceeded, "", "", nil)
	res.AppImage = ai
	if st, err := r.s.store.Site(ctx, site); err == nil {
		v := r.s.view(st)
		r.s.withApp(ctx, &v)
		res.Publication = &Publication{Site: v, Release: ver, Live: r.update.Live, PreviewURL: r.s.previewURL(site, ver)}
	}
	return res, nil
}
