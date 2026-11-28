package transfer

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// ExportZip writes a zip in the form of our export (manifest.json and one
// mboxrd file per folder) from mbox files written elsewhere with
// WriteMboxMessage. The restore of a mailbox from a backup builds one, so
// the messages reach the mail service through the import of our zip, with
// their folders, flags and dates.
type ExportZip struct {
	zw    *zip.Writer
	man   manifest
	paths *pathSet
	now   time.Time
}

// NewExportZip starts a zip on w.
func NewExportZip(w io.Writer, now time.Time) *ExportZip {
	return &ExportZip{zw: zip.NewWriter(w), man: manifest{Format: exportFormat, Version: 1, Folders: []manifestFolder{}},
		paths: newPathSet(), now: now}
}

// Folder adds a folder (name with "/" between levels) holding messages
// messages, whose mbox content is read from mbox (nil for an empty folder).
func (z *ExportZip) Folder(name string, subscribed bool, messages int, mbox io.Reader) error {
	if name == "" {
		return errors.New("a folder needs a name")
	}
	mf := manifestFolder{Name: name, Path: z.paths.add(name), Subscribed: subscribed, Messages: messages}
	if mbox != nil && messages > 0 {
		fw, err := z.zw.CreateHeader(&zip.FileHeader{Name: mf.Path, Method: zip.Deflate, Modified: z.now})
		if err != nil {
			return err
		}
		if _, err := io.Copy(fw, mbox); err != nil {
			return err
		}
	}
	z.man.Folders = append(z.man.Folders, mf)
	return nil
}

// Close writes the manifest and ends the zip.
func (z *ExportZip) Close() error {
	mw, err := z.zw.CreateHeader(&zip.FileHeader{Name: "manifest.json", Method: zip.Deflate, Modified: z.now})
	if err != nil {
		return err
	}
	enc := json.NewEncoder(mw)
	enc.SetIndent("", "  ")
	if err := enc.Encode(z.man); err != nil {
		return err
	}
	return z.zw.Close()
}
