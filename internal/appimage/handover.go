package appimage

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/build"
)

// BuildSource is what HandOver needs of the build service (*build.Client).
type BuildSource interface {
	Get(ctx context.Context, id uint64) (build.Build, error)
	Image(ctx context.Context, id uint64) (io.ReadCloser, error)
}

// ImageSink is what HandOver needs of the app service (*apps.Client).
type ImageSink interface {
	LoadImage(ctx context.Context, app, version string, archive io.Reader) (apps.Image, error)
}

// ErrMismatch: the app service loaded another image than the build
// service reported. Nothing of the build is trusted, so this is a failed
// hand-over, not a detail.
var ErrMismatch = errors.New("the app service received another image than the build made")

// HandOver streams the image of the successful image build id from the
// build service to the app service, which keeps it for version of app.
// The stream is cut at the archive limit; the app service checks the
// archive itself. It returns the image as the app service holds it.
func HandOver(ctx context.Context, from BuildSource, to ImageSink, id uint64, app, version string) (apps.Image, error) {
	b, err := from.Get(ctx, id)
	if err != nil {
		return apps.Image{}, err
	}
	if b.Kind != build.KindImage || b.State != build.StateSucceeded || !build.ImageIDRe.MatchString(b.ImageID) {
		return apps.Image{}, fmt.Errorf("build %d has no image to hand over", id)
	}
	if b.ImageArchiveBytes > apps.MaxImageArchiveBytes {
		return apps.Image{}, fmt.Errorf("the image of build %d is larger than %d MB", id, apps.MaxImageArchiveBytes>>20)
	}
	rc, err := from.Image(ctx, id)
	if err != nil {
		return apps.Image{}, err
	}
	defer rc.Close()
	img, err := to.LoadImage(ctx, app, version, &capped{r: rc, left: apps.MaxImageArchiveBytes})
	if err != nil {
		return apps.Image{}, err
	}
	if img.ID != b.ImageID {
		return img, ErrMismatch
	}
	return img, nil
}

// capped ends the stream with an error once it is longer than left, so a
// build service that sends more than it may is cut off on this side too.
type capped struct {
	r    io.Reader
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, ErrTooLarge
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return 0, ErrTooLarge
	}
	return n, err
}
