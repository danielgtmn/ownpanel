package panel

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/build"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// Ready-made images as the source of an app (#238). An app site is built
// from its linked source or runs a ready-made image (store.SiteApp.Image,
// never both: the store refuses the other). The app service never fetches
// images: a ready-made image becomes an image build whose Dockerfile is a
// single "FROM <image>" (build.Spec.From), fetched by the build service
// through its isolated pipeline and handed over like every image. The
// build is a run of its own kind (store.SourceImage, the image in
// Run.Repository), so its log, cancelling and "Build now" work as for a
// repository; each build fetches the tag again and makes a new version,
// which names the digest the registry gave (store.AppVersion.FromDigest),
// so going back works as for every app.

// cleanAppImage returns a ready-made image in the form it is kept, ""
// for none, or why it is refused.
func cleanAppImage(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	if err := build.ValidFrom(ref); err != nil {
		return "", errorf(Invalid, "%v", err)
	}
	return ref, nil
}

// SetSiteImage sets the ready-made image an app site runs and starts a
// build that fetches it; "" removes the image, so the site is built from a
// source it is linked to next. Refused while a source is linked. Who may
// change the site's app settings may do this.
func (s *Service) SetSiteImage(ctx context.Context, a Actor, name, image string) (Site, error) {
	site, err := s.visibleSite(ctx, a, name)
	if err != nil {
		return Site{}, err
	}
	if err := needWrite(a); err != nil {
		return Site{}, err
	}
	if site.Kind != store.SiteKindApp {
		return Site{}, errorf(NotFound, "app not found: this site does not run as an app")
	}
	clean, err := cleanAppImage(image)
	if err != nil {
		return Site{}, err
	}
	if clean != "" && !s.PublishingAvailable() {
		return Site{}, errorf(Unavailable, "this server does not build sites")
	}
	if _, err := s.store.SetSiteAppImage(ctx, site.Name, clean); err != nil {
		return Site{}, storeError(err)
	}
	detail := clean
	if detail == "" {
		detail = "none"
	}
	s.record(ctx, a, "site.image", site.Name, detail)
	if clean != "" {
		if _, err := s.startImageBuild(ctx, a, site.Name, clean); err != nil {
			return Site{}, err
		}
	}
	return s.Site(ctx, a, site.Name)
}

// startImageBuild records a run that fetches the site's ready-made image
// and wakes the runner. A queued run of the site is replaced.
func (s *Service) startImageBuild(ctx context.Context, a Actor, site, image string) (Run, error) {
	r, err := s.store.AddRun(ctx, store.Run{
		Site: site, Trigger: RunTriggerManual, SourceKind: store.SourceImage, Repository: image, Pusher: a.label(),
	}, runReplacedDetail, RunsKept)
	if err != nil {
		return Run{}, storeError(err)
	}
	s.record(ctx, a, "site.build-start", site, "ready-made image "+image)
	s.wakeRunner()
	return s.viewRun(r), nil
}

// siteImage returns the ready-made image of a site, "" for none (also for
// sites that are no app).
func (s *Service) siteImage(ctx context.Context, site store.Site) (string, error) {
	if site.Kind != store.SiteKindApp {
		return "", nil
	}
	set, err := s.store.SiteApp(ctx, site.Name)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", storeError(err)
	}
	return set.Image, nil
}

// buildImageRun builds a run of a ready-made image (the runner took it):
// the image named in the run, if it is still the site's.
func (s *Service) buildImageRun(ctx context.Context, run store.Run) error {
	st, err := s.store.Site(ctx, run.Site)
	if err != nil {
		return storeError(err)
	}
	image, err := s.siteImage(ctx, st)
	switch {
	case err != nil:
		return err
	case image == "":
		return errorf(Conflict, "the site no longer runs a ready-made image")
	case image != run.Repository:
		return errorf(Conflict, "the image of the site changed; build it again")
	}
	_, err = s.BuildSite(ctx, System, BuildRequest{Site: run.Site, Live: true, RunID: run.ID, From: image})
	return err
}

// startAppImageBuild starts the first build of an app site created with a
// ready-made image. The site exists either way: a failure is logged and
// "Build now" tries again.
func (s *Service) startAppImageBuild(ctx context.Context, a Actor, site, image string) {
	if image == "" {
		return
	}
	if _, err := s.startImageBuild(ctx, a, site, image); err != nil {
		slog.Warn("starting the first build of an app site", "site", site, "err", err)
	}
}
