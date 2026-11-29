package backup

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
)

// AppDataDir is the folder of a backup that holds the data of the apps
// (#147): AppDataDir/<app>/ with the app's files, its format, key and owners
// (see apps.PathData). Backup targets keep it as a part of its own, backed
// up with the sites.
const AppDataDir = apps.DataPrefix

// AppDataSource is where the data of the apps comes from: the app service
// (it reads each app's folder as the app user, never as root). The streams
// are the apps' own files: everything in them is checked
// (appdata.Check) before it reaches a backup.
type AppDataSource struct {
	// Apps lists the apps that have data.
	Apps func(ctx context.Context) ([]string, error)
	// Write writes the data stream of one app.
	Write func(ctx context.Context, app string, w io.Writer) error
}

// AppDataStats is what WriteAppData wrote.
type AppDataStats struct {
	Apps                  int
	Files, Bytes, Skipped int64
	// Left are the apps left out by choice, Failed those whose data
	// could not be had (FailedErr says why for the first).
	Left, Failed []string
	FailedErr    error
	// Warned are apps whose data is in the backup whole (Check accepted
	// all of it) but whose copy ended with an error afterwards
	// (WarnedErr for the first).
	Warned    []string
	WarnedErr error
}

// WriteAppData writes the data of every app (but those in except) to tw
// under AppDataDir, in tree order. With stream (a backup target), entries
// the app service could not read are reported (repo.PAXSkipped). No app
// can make the backup fail: an app whose data cannot be had at all (its
// stream fails before its first entry) is left out, and one whose stream
// breaks off in the middle ends with its owners file reported as left out
// (appdata.MarkBrokeOff), so it is never taken for complete; both are
// named in the stats. Only errors of tw end it.
func WriteAppData(ctx context.Context, tw *tar.Writer, src AppDataSource, stream bool, except []string) (AppDataStats, error) {
	var st AppDataStats
	list, err := src.Apps(ctx)
	if err != nil {
		return st, fmt.Errorf("listing the apps' data: %w", err)
	}
	slices.Sort(list)
	list = slices.Compact(list)
	if err := tw.WriteHeader(&tar.Header{Name: AppDataDir + "/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: time.Now(), Format: tar.FormatPAX}); err != nil {
		return st, err
	}
	for _, app := range list {
		if !apps.ValidApp(app) {
			continue
		}
		if slices.Contains(except, app) {
			st.Left = append(st.Left, app)
			continue
		}
		cs, err := copyAppData(ctx, tw, src, app, stream)
		var late *lateError
		if errors.As(err, &late) {
			st.Warned = append(st.Warned, app)
			if st.WarnedErr == nil {
				st.WarnedErr = fmt.Errorf("%s: %w", app, late.err)
			}
			err = nil
		}
		if err != nil {
			var early *earlyError
			if errors.As(err, &early) {
				st.Failed = append(st.Failed, app)
				if st.FailedErr == nil {
					st.FailedErr = fmt.Errorf("%s: %w", app, early.err)
				}
				continue
			}
			// Check says ErrBrokeOff once it wrote an entry; any other
			// error of Check comes before it wrote anything.
			if errors.Is(err, appdata.ErrBrokeOff) {
				if merr := appdata.MarkBrokeOff(tw, app); merr != nil {
					return st, merr
				}
			}
			st.Failed = append(st.Failed, app)
			if st.FailedErr == nil {
				st.FailedErr = fmt.Errorf("%s: %w", app, err)
			}
			continue
		}
		st.Apps++
		st.Files += cs.Files
		st.Bytes += cs.Bytes
		st.Skipped += cs.Skipped
	}
	return st, nil
}

// earlyError: an app's stream failed before anything of it was written.
type earlyError struct{ err error }

func (e *earlyError) Error() string { return e.err.Error() }

// lateError: the stream was whole (Check accepted it to its owners file),
// the copy failed only afterwards (its helper's exit): the data in the
// backup is complete, and the error a warning.
type lateError struct{ err error }

func (e *lateError) Error() string { return e.err.Error() }

func copyAppData(ctx context.Context, tw *tar.Writer, src AppDataSource, app string, stream bool) (appdata.Stats, error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := src.Write(ctx, app, pw)
		pw.CloseWithError(err)
		done <- err
	}()
	// Nothing reaches tw before the stream's first entry was read: a
	// stream that fails at once leaves no trace in the backup.
	head := &peekReader{r: pr}
	if err := head.peek(); err != nil {
		pr.CloseWithError(err)
		werr := <-done
		return appdata.Stats{}, &earlyError{errors.Join(werr, ignoreEOF(err))}
	}
	st, err := appdata.Check(head, tw, appdata.CheckOptions{From: app, To: app, KeepSkipped: stream})
	pr.CloseWithError(errStreamRead)
	werr := <-done
	if err != nil {
		return st, err
	}
	if werr != nil && !errors.Is(werr, errStreamRead) && !errors.Is(werr, io.ErrClosedPipe) {
		return st, &lateError{werr}
	}
	return st, nil
}

// errStreamRead ends a stream that was read to its end.
var errStreamRead = errors.New("the data was read")

func ignoreEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// peekReader reads one block ahead.
type peekReader struct {
	r   io.Reader
	buf []byte
}

func (p *peekReader) peek() error {
	b := make([]byte, 512)
	n, err := io.ReadFull(p.r, b)
	p.buf = b[:n]
	if n == 0 {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	return nil
}

func (p *peekReader) Read(b []byte) (int, error) {
	if len(p.buf) > 0 {
		n := copy(b, p.buf)
		p.buf = p.buf[n:]
		return n, nil
	}
	return p.r.Read(b)
}
