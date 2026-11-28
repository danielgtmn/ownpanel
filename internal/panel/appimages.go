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
}

// AppImage is the image a successful app build handed to the app service.
type AppImage struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	// Bytes is its size in the app service; Ports the ports it declares.
	Bytes int64 `json:"bytes"`
	Ports []int `json:"ports,omitempty"`
	// Recipe is build.RecipeDockerfile or the preset it was built with.
	Recipe string `json:"recipe"`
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
	res, _ := r.end(RunSucceeded, "", "", nil)
	res.AppImage = &AppImage{ID: img.ID, Version: r.req.App.Version, Bytes: img.Bytes, Ports: b.ImagePorts, Recipe: b.Recipe}
	return res, nil
}
