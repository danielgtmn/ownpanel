package repo

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/danielgtmn/depot"
)

// objectID is the HMAC-SHA256 of content under the naming key, in hex.
func (r *Repo) objectID(content []byte) string {
	k := r.objectKey(content)
	return k.id()
}

// objectKey is the HMAC-SHA256 of content under the naming key.
func (r *Repo) objectKey(content []byte) objKey {
	m := hmac.New(sha256.New, r.nameKey)
	m.Write(content)
	var k objKey
	m.Sum(k[:0])
	return k
}

func objectName(id string) string { return objectsPrefix + id[:2] + "/" + id }

// parseObjectName returns the id of a valid object name.
func parseObjectName(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, objectsPrefix)
	if !ok || len(rest) != 2+1+64 || rest[2] != '/' {
		return "", false
	}
	id := rest[3:]
	if !isHex(id, 64) || rest[:2] != id[:2] {
		return "", false
	}
	return id, true
}

// sealObject returns the sealed form of one chunk: compressed when that is
// smaller.
func (r *Repo) sealObject(id string, content []byte) []byte {
	plain := append([]byte{flagPlain}, content...)
	if len(content) >= 64 {
		var buf bytes.Buffer
		buf.WriteByte(flagDeflate)
		fw, _ := flate.NewWriter(&buf, flate.BestSpeed)
		fw.Write(content)
		fw.Close()
		if buf.Len() < len(plain) {
			plain = buf.Bytes()
		}
	}
	return r.box.Seal(plain, objectName(id))
}

// putObject uploads one chunk. Put, not PutNew: a blob of that name can only
// hold the same content.
func (r *Repo) putObject(ctx context.Context, id string, content []byte) (int64, error) {
	sealed := r.sealObject(id, content)
	if err := r.store.Put(ctx, objectName(id), bytes.NewReader(sealed), int64(len(sealed)), nil); err != nil {
		return 0, fmt.Errorf("backup: upload object: %w", err)
	}
	return int64(len(sealed)), nil
}

// readObject downloads, opens and verifies one chunk: it must open under its
// name, decompress to at most maxChunkSize bytes and hash to its id.
func (r *Repo) readObject(ctx context.Context, id string) ([]byte, error) {
	sealed, err := readAll(ctx, r.store, objectName(id), r.maxObjectSize())
	if errors.Is(err, depot.ErrNotFound) {
		return nil, fmt.Errorf("%w: object %s is missing", ErrFormat, id)
	}
	if err != nil {
		return nil, err
	}
	return r.openObject(id, sealed)
}

func (r *Repo) openObject(id string, sealed []byte) ([]byte, error) {
	plain, err := r.box.Open(sealed, objectName(id))
	if err != nil || len(plain) == 0 {
		return nil, fmt.Errorf("%w: object %s does not open", ErrFormat, id)
	}
	var content []byte
	switch plain[0] {
	case flagPlain:
		content = plain[1:]
	case flagDeflate:
		fr := flate.NewReader(bytes.NewReader(plain[1:]))
		content, err = io.ReadAll(io.LimitReader(fr, maxChunkSize+1))
		if err != nil || len(content) > maxChunkSize {
			return nil, fmt.Errorf("%w: object %s", ErrFormat, id)
		}
	default:
		return nil, fmt.Errorf("%w: object %s", ErrFormat, id)
	}
	if len(content) > maxChunkSize || !hmac.Equal([]byte(r.objectID(content)), []byte(id)) {
		return nil, fmt.Errorf("%w: object %s does not match its name", ErrFormat, id)
	}
	return content, nil
}

// listObjects returns the ids of every object on the target, with the size
// of the stored blob. Names that are not objects are skipped (Check reports
// them).
func (r *Repo) listObjects(ctx context.Context) (map[objKey]int64, error) {
	objs := make(map[objKey]int64)
	err := r.store.List(ctx, objectsPrefix, func(info depot.Info) error {
		if id, ok := parseObjectName(info.Name); ok {
			objs[keyOf(id)] = info.Size
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("backup: list objects: %w", err)
	}
	return objs, nil
}

// objKey is an object id in binary, to keep large sets of ids small.
type objKey [32]byte

// keyOf converts a valid id (64 hex digits).
func keyOf(id string) objKey {
	var k objKey
	hex.Decode(k[:], []byte(id))
	return k
}

func (k objKey) id() string { return hex.EncodeToString(k[:]) }
