package storagecore

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// DirMoveStorage contains the operations needed to move a directory tree.
type DirMoveStorage interface {
	MakeDir(ctx context.Context, p string) error
	Delete(ctx context.Context, p string) error
	Stat(ctx context.Context, p string) (Entry, error)
	Walk(ctx context.Context, p string, fn func(Entry) error) error
	Get(ctx context.Context, p string) ([]byte, error)
	Put(ctx context.Context, p string, contents []byte) error
}

// revisionedMoveFiles lets providers copy and delete the same observed revision.
type revisionedMoveFiles interface {
	CopyMoveFile(ctx context.Context, src, dst string) (revision string, err error)
	DeleteMoveFile(ctx context.Context, src, revision string) error
}

// moveDirectories lets a backend remove a directory without redispatching to file deletion.
type moveDirectories interface {
	DeleteMoveDirectory(ctx context.Context, name string) error
}

// typedMoveDestination lets a backend roll back colliding file and directory entries by kind.
type typedMoveDestination interface {
	DeleteMoveDestination(ctx context.Context, entry Entry) error
}

// MoveDir moves a directory tree using a copy phase followed by source
// deletion. It rolls back destination entries when copying fails. Once source
// deletion begins, an error may leave the complete destination and the
// undeleted source remainder because deleting copied data would risk data loss.
// Walk callbacks may include the source root itself more than once; those root
// entries are ignored because the root is created and deleted explicitly.
func MoveDir(ctx context.Context, disk DirMoveStorage, src, dst string) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	srcPath, err := NormalizePath(src)
	if err != nil {
		return err
	}
	dstPath, err := NormalizePath(dst)
	if err != nil {
		return err
	}
	if srcPath == "" || dstPath == "" {
		return fmt.Errorf("%w: directory move requires non-root paths", ErrForbidden)
	}
	if strings.HasPrefix(dstPath, srcPath+"/") {
		return fmt.Errorf("%w: destination cannot be inside source directory", ErrForbidden)
	}

	srcEntry, err := disk.Stat(ctx, srcPath)
	if err != nil {
		return fmt.Errorf("storage: stat move source %q: %w", srcPath, err)
	}
	if !srcEntry.IsDir {
		return fmt.Errorf("%w: source path %q is not a directory", ErrUnsupported, srcPath)
	}
	if srcPath == dstPath {
		return nil
	}
	if _, err := disk.Stat(ctx, dstPath); err == nil {
		return fmt.Errorf("%w: destination %q already exists", ErrForbidden, dstPath)
	} else if !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("storage: stat move destination %q: %w", dstPath, err)
	}

	entries, err := collectMoveEntries(ctx, disk, srcPath)
	if err != nil {
		return err
	}
	created := make([]Entry, 0, len(entries)+1)
	deleteFiles := make(map[string]func(context.Context) error)
	revisioned, _ := disk.(revisionedMoveFiles)
	created = append(created, Entry{Path: dstPath, IsDir: true})
	if err := disk.MakeDir(ctx, dstPath); err != nil {
		return rollbackMove(ctx, disk, created, fmt.Errorf("storage: create move destination %q: %w", dstPath, err))
	}

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return rollbackMove(ctx, disk, created, err)
		}
		rel := strings.TrimPrefix(entry.Path, srcPath+"/")
		targetPath := path.Join(dstPath, rel)
		if entry.IsDir {
			created = append(created, Entry{Path: targetPath, IsDir: true})
			if err := disk.MakeDir(ctx, targetPath); err != nil {
				return rollbackMove(ctx, disk, created, fmt.Errorf("storage: create move directory %q: %w", targetPath, err))
			}
			continue
		}
		if revisioned != nil {
			created = append(created, Entry{Path: targetPath})
			revision, err := revisioned.CopyMoveFile(ctx, entry.Path, targetPath)
			if err != nil {
				return rollbackMove(ctx, disk, created, fmt.Errorf("storage: copy move source %q: %w", entry.Path, err))
			}
			deleteFiles[entry.Path] = func(ctx context.Context) error {
				return revisioned.DeleteMoveFile(ctx, entry.Path, revision)
			}
			continue
		}
		data, err := disk.Get(ctx, entry.Path)
		if err != nil {
			return rollbackMove(ctx, disk, created, fmt.Errorf("storage: read move source %q: %w", entry.Path, err))
		}
		checksum := sha256.Sum256(data)
		created = append(created, Entry{Path: targetPath})
		if err := disk.Put(ctx, targetPath, data); err != nil {
			return rollbackMove(ctx, disk, created, fmt.Errorf("storage: write move destination %q: %w", targetPath, err))
		}
		deleteFiles[entry.Path] = func(ctx context.Context) error {
			return deleteUnchangedMoveFile(ctx, disk, entry.Path, checksum)
		}
	}

	deletionStarted := false
	for i := len(entries) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			if !deletionStarted {
				return rollbackMove(ctx, disk, created, err)
			}
			return err
		}
		entry := entries[i]
		deletionStarted = true
		var err error
		if entry.IsDir {
			err = deleteMoveDirectory(ctx, disk, entry.Path)
		} else {
			err = deleteFiles[entry.Path](ctx)
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("storage: delete move source %q: %w", entry.Path, err)
		}
	}
	if err := ctx.Err(); err != nil {
		if !deletionStarted {
			return rollbackMove(ctx, disk, created, err)
		}
		return err
	}
	deletionStarted = true
	if err := deleteMoveDirectory(ctx, disk, srcPath); err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("storage: delete move source %q: %w", srcPath, err)
	}
	return nil
}

// deleteMoveDirectory never intentionally applies directory cleanup to a replacement file.
func deleteMoveDirectory(ctx context.Context, disk DirMoveStorage, name string) error {
	if directories, ok := disk.(moveDirectories); ok {
		return directories.DeleteMoveDirectory(ctx, name)
	}
	entry, err := disk.Stat(ctx, name)
	if err != nil {
		return err
	}
	if !entry.IsDir {
		return fmt.Errorf("%w: moved directory was replaced by a file", ErrConflict)
	}
	return disk.Delete(ctx, name)
}

// deleteUnchangedMoveFile avoids deleting an observed rewrite on backends
// without conditional deletion. Callers must hold exclusive access across the
// comparison and delete because these backends cannot make the pair atomic.
func deleteUnchangedMoveFile(ctx context.Context, disk DirMoveStorage, name string, checksum [sha256.Size]byte) error {
	data, err := disk.Get(ctx, name)
	if err != nil {
		return err
	}
	if sha256.Sum256(data) != checksum {
		return fmt.Errorf("%w: source changed after copy", ErrConflict)
	}
	return disk.Delete(ctx, name)
}

// collectMoveEntries validates and sorts the full source tree before any
// destination mutation so walk failures cannot leave partial destinations.
func collectMoveEntries(ctx context.Context, disk DirMoveStorage, srcPath string) ([]Entry, error) {
	var entries []Entry
	seen := make(map[Entry]struct{})
	_, supportsCollisions := disk.(typedMoveDestination)
	err := disk.Walk(ctx, srcPath, func(entry Entry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Path == "" || entry.Path == srcPath {
			return nil
		}
		entryPath, err := NormalizePath(entry.Path)
		if err != nil || entryPath != entry.Path || !strings.HasPrefix(entryPath, srcPath+"/") {
			return fmt.Errorf("%w: walk returned path %q outside source %q", ErrForbidden, entry.Path, srcPath)
		}
		identity := Entry{Path: entryPath, IsDir: supportsCollisions && entry.IsDir}
		if _, exists := seen[identity]; exists {
			return fmt.Errorf("%w: walk returned duplicate path %q", ErrForbidden, entryPath)
		}
		seen[identity] = struct{}{}
		entry.Path = entryPath
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("storage: walk move source %q: %w", srcPath, err)
	}

	slices.SortFunc(entries, func(a, b Entry) int {
		aDepth := strings.Count(a.Path, "/")
		bDepth := strings.Count(b.Path, "/")
		if aDepth != bDepth {
			return aDepth - bDepth
		}
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Path, b.Path)
	})
	return entries, nil
}

// rollbackMove removes destination paths in reverse creation order using a
// context detached from caller cancellation so cancellation cannot skip cleanup.
func rollbackMove(ctx context.Context, disk DirMoveStorage, created []Entry, moveErr error) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var cleanupErrs []error
	typed, _ := disk.(typedMoveDestination)
	for i := len(created) - 1; i >= 0; i-- {
		if err := cleanupCtx.Err(); err != nil {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("storage: move rollback deadline: %w", err))
			break
		}
		entry := created[i]
		var err error
		if typed != nil {
			err = typed.DeleteMoveDestination(cleanupCtx, entry)
		} else {
			err = disk.Delete(cleanupCtx, entry.Path)
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("storage: roll back move destination %q: %w", entry.Path, err))
		}
	}
	if len(cleanupErrs) == 0 {
		return moveErr
	}
	return errors.Join(moveErr, errors.Join(cleanupErrs...))
}
