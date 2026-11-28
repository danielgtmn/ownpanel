package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Images of versions (#142). The panel hands the image of a version, built
// by the build service, to the app service:
//
//	PUT /apps/{app}/{version}/image   body: the image as an OCI archive → Image
//
// The service checks the archive as it arrives (internal/appimage), loads
// it and keeps it for that version, also while the version does not run,
// so the version can be run (again) later. It counts against the app's
// share of the images area. DELETE /apps/{app}/{version} lets go of it;
// an image no version keeps or runs is removed. A version that keeps an
// image or runs already gets none (409): a new image is a new version.

// MaxImageArchiveBytes bounds an image archive the service accepts, and
// MaxImageLayers its layers (the build service's own limits are the same).
const (
	MaxImageArchiveBytes int64 = 1 << 30
	MaxImageLayers             = 127
	// loadTimeout bounds handing over and loading one image.
	loadTimeout = 30 * time.Minute
)

// LoadImage sends the image archive of version of app to the service,
// which checks it, loads it and keeps it for that version. The archive is
// read to its end or until it is refused.
func (c *Client) LoadImage(ctx context.Context, app, version string, archive io.Reader) (Image, error) {
	p, err := versionPath(app, version, "/image")
	if err != nil {
		return Image{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://app-service"+p, archive)
	if err != nil {
		return Image{}, err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	// The service's other answers are quick; this one takes as long as the
	// image takes (the context bounds it).
	hc := &http.Client{Transport: c.hc.Transport}
	resp, err := hc.Do(req)
	if err != nil {
		return Image{}, fmt.Errorf("app service: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return Image{}, answerError(resp)
	}
	var img Image
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswerBytes)).Decode(&img); err != nil {
		return Image{}, fmt.Errorf("app service: unreadable answer: %w", err)
	}
	return img, nil
}

// answerError is the Error of an answer that is not a success.
func answerError(resp *http.Response) error {
	text, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	msg := strings.TrimSpace(strings.Map(printable, strings.ToValidUTF8(string(text), "?")))
	if msg == "" {
		msg = "the app service answered " + resp.Status
	}
	return &Error{Status: resp.StatusCode, Message: msg}
}
