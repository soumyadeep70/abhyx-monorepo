// Package filestore saves uploaded files behind an interface so local disk
// can later be swapped for S3/GCS without touching callers: callers only keep
// the URL returned by Save, never the bytes.
package filestore

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"

	"github.com/google/uuid"
)

// Store persists blobs.
type Store interface {
	// Save writes data and returns the URL/path to persist.
	Save(name string, data []byte) (url string, err error)
	// Delete removes a previously saved file (missing files are not an error).
	Delete(url string) error
}

// Local writes under Root/<subdir> and returns "/uploads/<subdir>/<file>".
//
// TRADEOFF (unchanged from the original): local disk is not durable across
// container replacement. Mount a volume or swap in an object-store Store
// before running more than one instance.
type Local struct {
	Root   string // e.g. "uploads"
	Subdir string // e.g. "resumes"
}

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

func (l Local) dir() string { return filepath.Join(l.Root, l.Subdir) }

func (l Local) Save(name string, data []byte) (string, error) {
	if err := os.MkdirAll(l.dir(), 0o750); err != nil {
		return "", err
	}
	safe := fmt.Sprintf("%s-%s", uuid.NewString(), unsafeName.ReplaceAllString(path.Base(name), "_"))
	if err := os.WriteFile(filepath.Join(l.dir(), safe), data, 0o600); err != nil {
		return "", err
	}
	return "/uploads/" + l.Subdir + "/" + safe, nil
}

func (l Local) Delete(url string) error {
	err := os.Remove(filepath.Join(l.dir(), path.Base(url)))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
