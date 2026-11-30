package storage

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/domain"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}

func TestKeyIncludesTheAttempt(t *testing.T) {
	id := uuid.MustParse("0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f01")
	assert.Equal(t, "comparisons/0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f01/attempt-2/before.png", Key(id, 2, "before"))
	assert.NotEqual(t, Key(id, 1, "before"), Key(id, 2, "before"))
}

func TestPutReadDelete(t *testing.T) {
	s, dir := newStore(t)
	key := "comparisons/abc/attempt-1/before.png"
	require.NoError(t, s.Put(key, []byte("png-bytes")))

	data, err := s.Read(key)
	require.NoError(t, err)
	assert.Equal(t, []byte("png-bytes"), data)

	// Overwrite is atomic and leaves no temp file behind.
	require.NoError(t, s.Put(key, []byte("second")))
	entries, err := os.ReadDir(filepath.Join(dir, "comparisons", "abc", "attempt-1"))
	require.NoError(t, err)
	require.Len(t, entries, 1)

	require.NoError(t, s.Delete(key))
	_, err = s.Read(key)
	assert.ErrorIs(t, err, ErrMissing)
	require.NoError(t, s.Delete(key), "deleting twice is fine")
	_, err = os.Stat(filepath.Join(dir, "comparisons"))
	assert.True(t, os.IsNotExist(err), "empty directories are removed")
}

func TestKeysCannotEscapeTheRoot(t *testing.T) {
	s, dir := newStore(t)
	for _, key := range []string{
		"", "..", "../x.png", "a/../x.png", "/etc/passwd", `a\b.png`, "a//b.png", ".hidden", "a/.hidden",
		"a/b..c", "C:/x.png", "a/b/c/d/e/f/g/h/i.png", "a b.png", "x\x00y",
	} {
		assert.ErrorIs(t, s.Put(key, []byte("x")), ErrInvalidKey, key)
		_, err := s.Read(key)
		assert.ErrorIs(t, err, ErrInvalidKey, key)
		assert.ErrorIs(t, s.Delete(key), ErrInvalidKey, key)
	}
	entries, err := os.ReadDir(filepath.Dir(dir))
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotEqual(t, "x.png", e.Name())
	}
}

func TestSizeCap(t *testing.T) {
	s, _ := newStore(t)
	require.ErrorIs(t, s.Put("a/b.png", nil), ErrTooLarge)
	require.ErrorIs(t, s.Put("a/b.png", make([]byte, domain.MaxArtifactBytes+1)), ErrTooLarge)
	require.NoError(t, s.Put("a/b.png", make([]byte, domain.MaxArtifactBytes)))

	// A file that grew behind the store's back is refused on read too.
	root := s.root.Name()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a", "c.png"), make([]byte, domain.MaxArtifactBytes+1), 0o600))
	_, err := s.Read("a/c.png")
	assert.ErrorIs(t, err, ErrTooLarge)
}

func TestListSkipsTempFilesAndReportsModTimes(t *testing.T) {
	s, dir := newStore(t)
	require.NoError(t, s.Put("a/one.png", bytes.Repeat([]byte("x"), 3)))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a", ".one.png.dead.tmp"), []byte("tmp"), 0o600))
	old := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "a", "one.png"), old, old))

	files, err := s.List()
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "a/one.png", files[0].Key)
	assert.WithinDuration(t, old, files[0].ModTime, time.Second)
}

func TestOpenFailsWhenTheDirectoryIsAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	_, err := Open(file)
	require.Error(t, err)
}
