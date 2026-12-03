package storagetest

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/goforj/storage"
	"github.com/goforj/storage/storagecore"
)

type contractMemoryStorage struct {
	files map[string][]byte
	dirs  map[string]struct{}
}

// newContractMemoryStorage creates the minimal deterministic backend used to exercise the shared suite itself.
func newContractMemoryStorage() *contractMemoryStorage {
	return &contractMemoryStorage{
		files: map[string][]byte{},
		dirs:  map[string]struct{}{},
	}
}

// normalize applies the public path rules so the fixture does not weaken contract coverage.
func (s *contractMemoryStorage) normalize(p string) (string, error) {
	return storage.NormalizePath(p)
}

// Get returns an owned copy and classifies absent objects as ErrNotFound.
func (s *contractMemoryStorage) Get(ctx context.Context, p string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	normalized, err := s.normalize(p)
	if err != nil {
		return nil, err
	}
	data, ok := s.files[normalized]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return append([]byte(nil), data...), nil
}

// Put stores an owned copy and materializes its logical parent directories.
func (s *contractMemoryStorage) Put(ctx context.Context, p string, contents []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	normalized, err := s.normalize(p)
	if err != nil {
		return err
	}
	s.ensureDirChain(normalized)
	s.files[normalized] = append([]byte(nil), contents...)
	return nil
}

// MakeDir materializes the requested logical directory and its missing ancestors.
func (s *contractMemoryStorage) MakeDir(ctx context.Context, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	normalized, err := s.normalize(p)
	if err != nil {
		return err
	}
	if normalized == "" {
		return nil
	}
	s.ensureDirChain(normalized)
	s.dirs[normalized] = struct{}{}
	return nil
}

// Delete removes files or empty directories while rejecting non-empty directory deletion.
func (s *contractMemoryStorage) Delete(ctx context.Context, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	normalized, err := s.normalize(p)
	if err != nil {
		return err
	}
	if _, ok := s.files[normalized]; ok {
		delete(s.files, normalized)
		return nil
	}
	if _, ok := s.dirs[normalized]; ok {
		for file := range s.files {
			if strings.HasPrefix(file, normalized+"/") {
				return storage.ErrForbidden
			}
		}
		for dir := range s.dirs {
			if dir != normalized && strings.HasPrefix(dir, normalized+"/") {
				return storage.ErrForbidden
			}
		}
		delete(s.dirs, normalized)
		return nil
	}
	return storage.ErrNotFound
}

// Stat reports file size or directory identity and preserves ErrNotFound for misses.
func (s *contractMemoryStorage) Stat(ctx context.Context, p string) (storage.Entry, error) {
	if err := ctx.Err(); err != nil {
		return storage.Entry{}, err
	}
	normalized, err := s.normalize(p)
	if err != nil {
		return storage.Entry{}, err
	}
	data, ok := s.files[normalized]
	if ok {
		return storage.Entry{Path: normalized, Size: int64(len(data))}, nil
	}
	if _, ok := s.dirs[normalized]; ok {
		return storage.Entry{Path: normalized, IsDir: true}, nil
	}
	return storage.Entry{}, storage.ErrNotFound
}

// Exists reports file presence without treating logical directories as objects.
func (s *contractMemoryStorage) Exists(ctx context.Context, p string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	normalized, err := s.normalize(p)
	if err != nil {
		return false, err
	}
	_, ok := s.files[normalized]
	return ok, nil
}

// List returns sorted immediate children and reports a missing non-root prefix.
func (s *contractMemoryStorage) List(ctx context.Context, p string) ([]storage.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	normalized, err := s.normalize(p)
	if err != nil {
		return nil, err
	}
	entries := map[string]storage.Entry{}
	prefix := normalized
	if prefix != "" {
		prefix += "/"
	}
	for file, data := range s.files {
		if prefix != "" && !strings.HasPrefix(file, prefix) {
			continue
		}
		rest := strings.TrimPrefix(file, prefix)
		if rest == file && prefix != "" {
			continue
		}
		parts := strings.Split(rest, "/")
		child := parts[0]
		full := child
		if normalized != "" {
			full = normalized + "/" + child
		}
		if len(parts) == 1 {
			entries[full] = storage.Entry{Path: full, Size: int64(len(data))}
			continue
		}
		entries[full] = storage.Entry{Path: full, IsDir: true}
	}
	for dir := range s.dirs {
		if prefix != "" && !strings.HasPrefix(dir, prefix) {
			continue
		}
		rest := strings.TrimPrefix(dir, prefix)
		if rest == dir && prefix != "" {
			continue
		}
		parts := strings.Split(rest, "/")
		child := parts[0]
		full := child
		if normalized != "" {
			full = normalized + "/" + child
		}
		entries[full] = storage.Entry{Path: full, IsDir: true}
	}
	if normalized != "" && len(entries) == 0 {
		return nil, storage.ErrNotFound
	}
	result := make([]storage.Entry, 0, len(entries))
	for _, entry := range entries {
		result = append(result, entry)
	}
	slices.SortFunc(result, func(a, b storage.Entry) int {
		if a.Path < b.Path {
			return -1
		}
		if a.Path > b.Path {
			return 1
		}
		return 0
	})
	return result, nil
}

// Walk visits matching files and directories in lexical path order.
func (s *contractMemoryStorage) Walk(ctx context.Context, p string, fn func(storage.Entry) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	normalized, err := s.normalize(p)
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(s.files))
	for file := range s.files {
		if normalized == "" || file == normalized || strings.HasPrefix(file, normalized+"/") {
			paths = append(paths, file)
		}
	}
	for dir := range s.dirs {
		if normalized == "" || dir == normalized || strings.HasPrefix(dir, normalized+"/") {
			paths = append(paths, dir)
		}
	}
	slices.Sort(paths)
	for _, file := range paths {
		entry := storage.Entry{Path: file}
		if data, ok := s.files[file]; ok {
			entry.Size = int64(len(data))
		} else {
			entry.IsDir = true
		}
		if err := fn(entry); err != nil {
			return err
		}
	}
	if normalized != "" && len(paths) == 0 {
		return storage.ErrNotFound
	}
	return nil
}

// Copy preserves the source by routing an owned read through the fixture's write semantics.
func (s *contractMemoryStorage) Copy(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := s.Get(ctx, src)
	if err != nil {
		return err
	}
	return s.Put(ctx, dst, data)
}

// Move uses the shared directory algorithm for trees and copy-delete semantics for files.
func (s *contractMemoryStorage) Move(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	srcEntry, err := s.Stat(ctx, src)
	if err != nil {
		return err
	}
	if srcEntry.IsDir {
		return storagecore.MoveDir(ctx, s, src, dst)
	}
	data, err := s.Get(ctx, src)
	if err != nil {
		return err
	}
	if err := s.Put(ctx, dst, data); err != nil {
		return err
	}
	return s.Delete(ctx, src)
}

// Close releases no resources for this test disk.
func (s *contractMemoryStorage) Close() error { return nil }

// URL returns a deterministic synthetic URL only for an existing file.
func (s *contractMemoryStorage) URL(ctx context.Context, p string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	normalized, err := s.normalize(p)
	if err != nil {
		return "", err
	}
	if _, ok := s.files[normalized]; !ok {
		return "", storage.ErrNotFound
	}
	return "https://example.test/" + normalized, nil
}

// ListPage checks cancellation before paginating the fixture's sorted listing.
func (s *contractMemoryStorage) ListPage(ctx context.Context, p string, offset, limit int) (storage.ListPageResult, error) {
	if err := ctx.Err(); err != nil {
		return storage.ListPageResult{}, err
	}
	entries, err := s.List(ctx, p)
	if err != nil {
		return storage.ListPageResult{}, err
	}
	return storage.PaginateEntries(entries, offset, limit), nil
}

// ensureDirChain records every logical ancestor needed for directory-aware listing.
func (s *contractMemoryStorage) ensureDirChain(p string) {
	dir := path.Dir(p)
	for dir != "." && dir != "" {
		s.dirs[dir] = struct{}{}
		next := path.Dir(dir)
		if next == dir {
			break
		}
		dir = next
	}
}

// ModTime reports a current timestamp only after confirming that the path exists.
func (s *contractMemoryStorage) ModTime(ctx context.Context, p string) (time.Time, error) {
	if _, err := s.Stat(ctx, p); err != nil {
		return time.Time{}, err
	}
	return time.Now().UTC(), nil
}

type unsupportedStorage struct {
	inner *contractMemoryStorage
}

type unsupportedPagedStorage struct {
	unsupportedStorage
}

// ListPage reports optional pagination as unsupported after capability discovery.
func (unsupportedPagedStorage) ListPage(ctx context.Context, _ string, _, _ int) (storage.ListPageResult, error) {
	if err := ctx.Err(); err != nil {
		return storage.ListPageResult{}, err
	}
	return storage.ListPageResult{}, storage.ErrUnsupported
}

// Get preserves the required read behavior of the inner fixture.
func (s unsupportedStorage) Get(ctx context.Context, p string) ([]byte, error) {
	return s.inner.Get(ctx, p)
}

// Put preserves the required write behavior of the inner fixture.
func (s unsupportedStorage) Put(ctx context.Context, p string, contents []byte) error {
	return s.inner.Put(ctx, p, contents)
}

// MakeDir preserves the required directory behavior of the inner fixture.
func (s unsupportedStorage) MakeDir(ctx context.Context, p string) error {
	return s.inner.MakeDir(ctx, p)
}

// Delete preserves the required removal behavior of the inner fixture.
func (s unsupportedStorage) Delete(ctx context.Context, p string) error {
	return s.inner.Delete(ctx, p)
}

// Stat preserves the required metadata behavior of the inner fixture.
func (s unsupportedStorage) Stat(ctx context.Context, p string) (storage.Entry, error) {
	return s.inner.Stat(ctx, p)
}

// Exists preserves the required presence behavior of the inner fixture.
func (s unsupportedStorage) Exists(ctx context.Context, p string) (bool, error) {
	return s.inner.Exists(ctx, p)
}

// List preserves the required listing behavior of the inner fixture.
func (s unsupportedStorage) List(ctx context.Context, p string) ([]storage.Entry, error) {
	return s.inner.List(ctx, p)
}

// Copy preserves the required copy behavior of the inner fixture.
func (s unsupportedStorage) Copy(ctx context.Context, src, dst string) error {
	return s.inner.Copy(ctx, src, dst)
}

// Move preserves the required move behavior of the inner fixture.
func (s unsupportedStorage) Move(ctx context.Context, src, dst string) error {
	return s.inner.Move(ctx, src, dst)
}

// Walk returns ErrUnsupported so the shared suite exercises its optional-operation branch.
func (s unsupportedStorage) Walk(ctx context.Context, _ string, _ func(storage.Entry) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return storage.ErrUnsupported
}

// Close releases no resources for this test disk.
func (s unsupportedStorage) Close() error { return nil }

// URL returns ErrUnsupported so the shared suite exercises its optional-operation branch.
func (s unsupportedStorage) URL(ctx context.Context, _ string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "", storage.ErrUnsupported
}

// TestRunStorageContractTests verifies that the shared suite accepts a complete conforming backend.
func TestRunStorageContractTests(t *testing.T) {
	RunStorageContractTests(t, newContractMemoryStorage())
}

// TestRunStorageContractTestsWithUnsupportedOptionals verifies optional pagination, Walk, and URL behavior.
func TestRunStorageContractTestsWithUnsupportedOptionals(t *testing.T) {
	RunStorageContractTests(t, unsupportedStorage{inner: newContractMemoryStorage()})
}

// TestRunStorageContractTestsWithUnsupportedPagination verifies the optional pagination sentinel is accepted.
func TestRunStorageContractTestsWithUnsupportedPagination(t *testing.T) {
	RunStorageContractTests(t, unsupportedPagedStorage{
		unsupportedStorage: unsupportedStorage{inner: newContractMemoryStorage()},
	})
}

// TestExtractPaths verifies path projection without reordering entries.
func TestExtractPaths(t *testing.T) {
	entries := []storage.Entry{
		{Path: "a"},
		{Path: "b"},
	}
	if got := extractPaths(entries); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("extractPaths = %v", got)
	}
}

// TestContractMemoryStorageListMissingRoot verifies the fixture preserves ErrNotFound for absent prefixes.
func TestContractMemoryStorageListMissingRoot(t *testing.T) {
	store := newContractMemoryStorage()
	if _, err := store.List(context.Background(), "missing"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("List missing error = %v", err)
	}
}
