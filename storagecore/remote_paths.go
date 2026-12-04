package storagecore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
)

// RemotePathBackend implements provider operations for normalized paths.
// List returns immediate children using a single component as each entry's Path.
type RemotePathBackend interface {
	Stat(ctx context.Context, name string) (Entry, error)
	List(ctx context.Context, name string) ([]Entry, error)
	Get(ctx context.Context, name string) ([]byte, error)
	Put(ctx context.Context, name string, contents []byte) error
	MakeDir(ctx context.Context, name string) error
	Delete(ctx context.Context, name string) error
	Copy(ctx context.Context, src, dst string) error
	Move(ctx context.Context, src, dst string) error
}

// RemotePathStorage applies common Storage path and directory semantics to a remote backend.
type RemotePathStorage struct {
	backend         RemotePathBackend
	caseInsensitive bool
}

// NewRemotePathStorage adapts a backend to the Storage interfaces and uses its path casing rules for containment.
func NewRemotePathStorage(backend RemotePathBackend, caseInsensitive bool) *RemotePathStorage {
	return &RemotePathStorage{backend: backend, caseInsensitive: caseInsensitive}
}

// Close returns nil because this adapter owns no resources.
func (d *RemotePathStorage) Close() error { return nil }

// remoteName normalizes one logical name and protects the synthetic root from mutation.
func remoteName(ctx context.Context, name string, allowRoot bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name, err := NormalizePath(name)
	if err != nil {
		return "", err
	}
	if name == "" && !allowRoot {
		return "", fmt.Errorf("%w: remote operation requires a non-root path", ErrForbidden)
	}
	return name, nil
}

// Get reads a complete remote file.
func (d *RemotePathStorage) Get(ctx context.Context, p string) ([]byte, error) {
	ctx = normalizeContext(ctx)
	name, err := remoteName(ctx, p, false)
	if err != nil {
		return nil, err
	}
	return d.backend.Get(ctx, name)
}

// ReadStream opens a normalized file when the provider supports streamed reads.
func (d *RemotePathStorage) ReadStream(ctx context.Context, p string) (io.ReadCloser, error) {
	ctx = normalizeContext(ctx)
	name, err := remoteName(ctx, p, false)
	if err != nil {
		return nil, err
	}
	stream, ok := d.backend.(interface {
		ReadStream(context.Context, string) (io.ReadCloser, error)
	})
	if !ok {
		return nil, ErrUnsupported
	}
	return stream.ReadStream(ctx, name)
}

// Put makes missing parent directories before writing a complete file.
func (d *RemotePathStorage) Put(ctx context.Context, p string, data []byte) error {
	ctx = normalizeContext(ctx)
	name, err := remoteName(ctx, p, false)
	if err != nil {
		return err
	}
	if err := d.MakeDir(ctx, path.Dir(name)); err != nil {
		return err
	}
	return d.backend.Put(ctx, name, data)
}

// MakeDir creates each missing directory from the root down.
func (d *RemotePathStorage) MakeDir(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	name, err := remoteName(ctx, p, true)
	if err != nil || name == "" {
		return err
	}
	entry, err := d.backend.Stat(ctx, name)
	if err == nil {
		if entry.IsDir {
			return nil
		}
		return fmt.Errorf("%w: path %q is a file", ErrForbidden, name)
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	if err := d.MakeDir(ctx, path.Dir(name)); err != nil {
		return err
	}
	err = d.backend.MakeDir(ctx, name)
	if errors.Is(err, ErrConflict) {
		// A concurrent creator can safely satisfy this request if the result is a directory.
		if entry, statErr := d.backend.Stat(ctx, name); statErr == nil && entry.IsDir {
			return nil
		}
	}
	return err
}

// Delete removes one addressable file or directory as supported by the backend.
func (d *RemotePathStorage) Delete(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	name, err := remoteName(ctx, p, false)
	if err != nil {
		return err
	}
	return d.backend.Delete(ctx, name)
}

// Stat reports metadata relative to the logical root.
func (d *RemotePathStorage) Stat(ctx context.Context, p string) (Entry, error) {
	ctx = normalizeContext(ctx)
	name, err := remoteName(ctx, p, true)
	if err != nil {
		return Entry{}, err
	}
	if name == "" {
		return Entry{IsDir: true}, nil
	}
	entry, err := d.backend.Stat(ctx, name)
	if err != nil {
		return Entry{}, err
	}
	entry.Path = name
	return entry, nil
}

// Exists separates missing entries from remote request errors.
func (d *RemotePathStorage) Exists(ctx context.Context, p string) (bool, error) {
	_, err := d.Stat(ctx, p)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// List returns immediate children with unambiguous, portable paths.
func (d *RemotePathStorage) List(ctx context.Context, p string) ([]Entry, error) {
	ctx = normalizeContext(ctx)
	name, err := remoteName(ctx, p, true)
	if err != nil {
		return nil, err
	}
	entries, err := d.backend.List(ctx, name)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(entries))
	for i, entry := range entries {
		if entry.Path == "" || strings.Contains(entry.Path, "/") {
			return nil, fmt.Errorf("%w: remote entry %q is not a single component", ErrUnsupported, entry.Path)
		}
		if err := ValidateEntryPath(entry.Path); err != nil {
			return nil, err
		}
		if _, found := seen[entry.Path]; found {
			return nil, fmt.Errorf("%w: duplicate name %q in %q", ErrConflict, entry.Path, name)
		}
		seen[entry.Path] = struct{}{}
		entries[i].Path = JoinPrefix(name, entry.Path)
	}
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	return entries, nil
}

// ListPage returns one offset-based window of the current directory.
func (d *RemotePathStorage) ListPage(ctx context.Context, p string, offset, limit int) (ListPageResult, error) {
	entries, err := d.List(ctx, p)
	if err != nil {
		return ListPageResult{}, err
	}
	return PaginateEntries(entries, offset, limit), nil
}

// Walk visits one file or descends through each directory in path order.
func (d *RemotePathStorage) Walk(ctx context.Context, p string, visit func(Entry) error) error {
	ctx = normalizeContext(ctx)
	entry, err := d.Stat(ctx, p)
	if err != nil {
		return err
	}
	if !entry.IsDir {
		return visit(entry)
	}
	return d.walkRemoteDir(ctx, entry.Path, visit)
}

// walkRemoteDir keeps only the current listing and its ancestors in memory.
func (d *RemotePathStorage) walkRemoteDir(ctx context.Context, p string, visit func(Entry) error) error {
	entries, err := d.List(ctx, p)
	if err != nil {
		return err
	}
	for _, child := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := visit(child); err != nil {
			return err
		}
		if child.IsDir {
			if err := d.walkRemoteDir(ctx, child.Path, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

// Copy resolves both paths and delegates a file copy to the backend.
func (d *RemotePathStorage) Copy(ctx context.Context, src, dst string) error {
	return d.relocate(normalizeContext(ctx), src, dst, false)
}

// Move resolves both paths and delegates relocation to the backend.
func (d *RemotePathStorage) Move(ctx context.Context, src, dst string) error {
	return d.relocate(normalizeContext(ctx), src, dst, true)
}

// relocate checks the source before creating destination directories.
func (d *RemotePathStorage) relocate(ctx context.Context, src, dst string, move bool) error {
	source, err := remoteName(ctx, src, false)
	if err != nil {
		return err
	}
	target, err := remoteName(ctx, dst, false)
	if err != nil {
		return err
	}
	entry, err := d.backend.Stat(ctx, source)
	if err != nil {
		return err
	}
	if entry.IsDir && !move {
		return ErrUnsupported
	}
	if source == target {
		return nil
	}
	ancestor, candidate := source, target
	if d.caseInsensitive {
		ancestor, candidate = strings.ToLower(ancestor), strings.ToLower(candidate)
	}
	if entry.IsDir && strings.HasPrefix(candidate, ancestor+"/") {
		return fmt.Errorf("%w: destination is inside the source directory", ErrForbidden)
	}
	if err := d.MakeDir(ctx, path.Dir(target)); err != nil {
		return err
	}
	if move {
		return d.backend.Move(ctx, source, target)
	}
	return d.backend.Copy(ctx, source, target)
}

// URL leaves remote content private unless a provider offers a scoped access URL.
func (d *RemotePathStorage) URL(ctx context.Context, p string) (string, error) {
	if _, err := remoteName(normalizeContext(ctx), p, false); err != nil {
		return "", err
	}
	return "", ErrUnsupported
}
