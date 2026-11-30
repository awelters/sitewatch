// Package storage is the local artifact file store. Keys are application-built relative paths under
// one root; every operation goes through os.Root so a key can never escape it.
package storage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/awelters/sitewatch/services/api-go/internal/domain"
)

const maxKeySegments = 8

var segmentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Errors returned by the store.
var (
	ErrInvalidKey = errors.New("invalid storage key")
	ErrTooLarge   = errors.New("artifact must be 1 byte to 5 MiB")
	ErrMissing    = errors.New("artifact content is missing")
	ErrWrite      = errors.New("the artifact could not be written")
)

// Key is the attempt-specific storage key, so a retry never rewrites bytes behind an id that was
// already exposed.
func Key(comparisonID uuid.UUID, attempt int32, role string) string {
	return fmt.Sprintf("comparisons/%s/attempt-%d/%s.png", comparisonID, attempt, role)
}

// Store is a directory of artifact files.
type Store struct {
	root *os.Root
}

// Open creates the directory if needed and opens it as the store root.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create artifact directory: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open artifact directory: %w", err)
	}
	return &Store{root: root}, nil
}

// Close releases the root handle.
func (s *Store) Close() error { return s.root.Close() }

func validKey(key string) (string, error) {
	segments := strings.Split(key, "/")
	if len(segments) < 1 || len(segments) > maxKeySegments {
		return "", ErrInvalidKey
	}
	for _, seg := range segments {
		if !segmentRE.MatchString(seg) || strings.Contains(seg, "..") {
			return "", ErrInvalidKey
		}
	}
	return path.Join(segments...), nil
}

// Put writes the bytes atomically (temp file, then rename).
func (s *Store) Put(key string, data []byte) error {
	name, err := validKey(key)
	if err != nil {
		return err
	}
	if len(data) < 1 || len(data) > domain.MaxArtifactBytes {
		return ErrTooLarge
	}
	dir := path.Dir(name)
	if err := s.root.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("%w: %w", ErrWrite, err)
	}
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	temp := path.Join(dir, "."+path.Base(name)+"."+hex.EncodeToString(suffix[:])+".tmp")
	if err := s.root.WriteFile(temp, data, 0o640); err != nil {
		_ = s.root.Remove(temp)
		return fmt.Errorf("%w: %w", ErrWrite, err)
	}
	if err := s.root.Rename(temp, name); err != nil {
		_ = s.root.Remove(temp)
		return fmt.Errorf("%w: %w", ErrWrite, err)
	}
	return nil
}

// Read returns the stored bytes, refusing anything over the 5 MiB cap.
func (s *Store) Read(key string) ([]byte, error) {
	name, err := validKey(key)
	if err != nil {
		return nil, err
	}
	f, err := s.root.Open(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrMissing
		}
		return nil, fmt.Errorf("open artifact: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, domain.MaxArtifactBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read artifact: %w", err)
	}
	if len(data) > domain.MaxArtifactBytes {
		return nil, ErrTooLarge
	}
	return data, nil
}

// Delete removes the file (missing is fine) and then any now-empty attempt/comparison directories.
func (s *Store) Delete(key string) error {
	name, err := validKey(key)
	if err != nil {
		return err
	}
	if err := s.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete artifact: %w", err)
	}
	dir := path.Dir(name)
	for dir != "." && dir != "/" {
		if s.root.Remove(dir) != nil {
			break
		}
		dir = path.Dir(dir)
	}
	return nil
}

// File describes a stored file for orphan sweeping.
type File struct {
	Key     string
	ModTime time.Time
}

// List returns every stored artifact file (temporary files are skipped).
func (s *Store) List() ([]File, error) {
	var out []File
	err := fs.WalkDir(s.root.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err //nolint:wrapcheck // surfaced by the walk below
		}
		out = append(out, File{Key: p, ModTime: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	return out, nil
}
