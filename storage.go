package storage

import (
	"context"

	"github.com/goforj/storage/storagecore"
)

// Storage is the public interface for interacting with a storage backend.
//
// Semantics:
//   - Put overwrites an existing object at the same path.
//   - MakeDir creates a directory-like prefix and may be implemented as a
//     backend-specific directory marker on object stores.
//   - List is one-level, non-recursive, and sorted lexicographically by Path.
//   - List with an empty path lists from the disk root or prefix root.
//   - Walk visits entries recursively in deterministic, driver-specific order.
//     List and Walk reject backend names that cannot round-trip through the path API.
//   - URL returns a usable access URL when the driver supports it.
//   - Copy overwrites the destination object when the backend supports copy semantics.
//   - Move relocates an object or directory tree and may be implemented as copy followed by delete.
//     Directory moves roll back destination entries if copying fails. A failure while deleting
//     the source may leave a complete destination alongside the undeleted source remainder.
//     Reserve the destination for an emulated move. Some backends also require exclusive
//     access to the source because they cannot condition deletion on its original revision.
//   - Unsupported operations should return ErrUnsupported.
//
// @group GoDoc
type Storage interface {
	// Close releases the resources owned by a disk. Close the manager for disks it opened.
	//
	// When upgrading, add `Close() error` to custom drivers and test doubles. Return `nil` when the disk has no resources to release.
	Close() error

	// Get reads the object at path.
	// @group Files
	//
	// Example: handle a canceled read
	//
	//	disk, err := storage.Build(context.Background(), memorystorage.Config{})
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	defer disk.Close()
	//
	//	ctx, cancel := context.WithCancel(context.Background())
	//	cancel()
	//
	//	_, err = disk.Get(ctx, "docs/readme.txt")
	//	fmt.Println(errors.Is(err, context.Canceled))
	//	// true
	Get(ctx context.Context, p string) ([]byte, error)

	// Put writes an object at path, overwriting any existing object.
	// @group Files
	//
	// Example: write an object
	//
	//	disk, err := storage.Build(context.Background(), memorystorage.Config{})
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	if err := disk.Put(context.Background(), "docs/readme.txt", []byte("hello")); err != nil {
	//		log.Fatal(err)
	//	}
	//
	//	entry, err := disk.Stat(context.Background(), "docs/readme.txt")
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	fmt.Println(entry.Path, entry.Size)
	//	// docs/readme.txt 5
	Put(ctx context.Context, p string, contents []byte) error

	// MakeDir creates a directory-like entry at path.
	MakeDir(ctx context.Context, p string) error

	// Delete removes the object at path.
	// @group Files
	//
	// Example: delete an object
	//
	//	disk, err := storage.Build(context.Background(), memorystorage.Config{})
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	const path = "docs/readme.txt"
	//	if err := disk.Put(context.Background(), path, []byte("hello")); err != nil {
	//		log.Fatalf("write file: %v", err)
	//	}
	//	if err := disk.Delete(context.Background(), path); err != nil {
	//		log.Fatalf("delete file: %v", err)
	//	}
	//
	//	exists, err := disk.Exists(context.Background(), path)
	//	if err != nil {
	//		log.Fatalf("check whether file exists: %v", err)
	//	}
	//	fmt.Println(exists)
	//	// false
	Delete(ctx context.Context, p string) error

	// Stat returns the entry at path.
	Stat(ctx context.Context, p string) (Entry, error)

	// Exists reports whether an object exists at path.
	Exists(ctx context.Context, p string) (bool, error)

	// List returns immediate children sorted by path. Pass an empty path to list the disk root.
	//
	// Each entry path is relative to the disk root. Use Walk to visit descendants.
	// @group Directories
	//
	// Example: list a directory
	//
	//	disk, err := storage.Build(context.Background(), memorystorage.Config{})
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	if err := disk.Put(context.Background(), "docs/readme.txt", []byte("hello")); err != nil {
	//		log.Fatal(err)
	//	}
	//
	//	entries, err := disk.List(context.Background(), "docs")
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	for _, entry := range entries {
	//		fmt.Println(entry.Path)
	//	}
	//	// docs/readme.txt
	List(ctx context.Context, p string) ([]Entry, error)

	// Walk visits entries recursively in deterministic path order.
	// @group Directories
	//
	// Example: walk a directory tree
	//
	//	disk, err := storage.Build(context.Background(), memorystorage.Config{})
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	if err := disk.Put(context.Background(), "docs/archive/guide.txt", []byte("hello")); err != nil {
	//		log.Fatal(err)
	//	}
	//
	//	if err := disk.Walk(context.Background(), "docs", func(entry storage.Entry) error {
	//		fmt.Println(entry.Path)
	//		// docs/archive
	//		// docs/archive/guide.txt
	//		return nil
	//	}); err != nil {
	//		log.Fatal(err)
	//	}
	Walk(ctx context.Context, p string, fn func(Entry) error) error

	// Copy copies the object at src to dst.
	Copy(ctx context.Context, src, dst string) error

	// Move moves the object or directory tree at src to dst.
	//
	// For directory moves implemented as copy and delete, reserve the destination
	// for the move. If copying fails, the driver rolls back entries it copied. If source deletion fails, the complete destination and some source entries can both remain.
	//
	// S3 rechecks the copied source before requesting an ETag-conditional delete. Pause source metadata and tag edits during the move. On general-purpose buckets, metadata can change without changing the ETag used by the delete.
	//
	// Rclone uses a native rename for local files when available. If the rename is unavailable, the destination must be unused. For Rclone moves that copy and delete, reserve the destination and pause source writes until the move returns. Rclone verifies the copy before deleting the source. When verification detects a change, the move returns ErrConflict and keeps the source.
	// @group Files
	//
	// Example: move an object
	//
	//	disk, err := storage.Build(context.Background(), memorystorage.Config{})
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	if err := disk.Put(context.Background(), "docs/readme.txt", []byte("hello")); err != nil {
	//		log.Fatal(err)
	//	}
	//
	//	if err := disk.Move(context.Background(), "docs/readme.txt", "archive/readme.txt"); err != nil {
	//		log.Fatal(err)
	//	}
	//	data, err := disk.Get(context.Background(), "archive/readme.txt")
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	fmt.Println(string(data))
	//	// hello
	Move(ctx context.Context, src, dst string) error

	// URL returns a usable access URL when the driver supports it.
	// @group Files
	//
	// Example: handle unsupported url generation
	//
	//	disk, err := storage.Build(context.Background(), memorystorage.Config{})
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//
	//	if err := disk.Put(context.Background(), "docs/readme.txt", []byte("hello")); err != nil {
	//		log.Fatal(err)
	//	}
	//
	//	_, err = disk.URL(context.Background(), "docs/readme.txt")
	//	fmt.Println("URL unsupported:", errors.Is(err, storage.ErrUnsupported))
	//	// URL unsupported: true
	URL(ctx context.Context, p string) (string, error)
}

// ListPageResult describes a paginated one-level directory listing.
// @group GoDoc
type ListPageResult = storagecore.ListPageResult

// PagedStorage exposes paginated one-level listing when a backend can support it.
// ListPage uses offsets. Use CursorStorage for backend-driven pagination.
// @group GoDoc
type PagedStorage interface {
	// ListPage returns one page of immediate children under path.
	//
	// The limit bounds the returned entries. Most drivers fetch the full current listing on each call. Use [cursor pagination](#cursor-pagination) for immediate children on S3 and GCS, or WalkObjects on S3 and Azure Blob for a flat object listing.
	// @group Directories
	//
	// Example: list one child at a time
	//
	//	disk, err := storage.Build(context.Background(), memorystorage.Config{})
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	if err := disk.Put(context.Background(), "docs/a.txt", []byte("a")); err != nil {
	//		log.Fatal(err)
	//	}
	//	if err := disk.Put(context.Background(), "docs/b.txt", []byte("b")); err != nil {
	//		log.Fatal(err)
	//	}
	//
	//	paged, ok := disk.(storage.PagedStorage)
	//	if !ok {
	//		log.Fatal("disk does not support pagination")
	//	}
	//
	//	for offset := 0; ; {
	//		page, err := paged.ListPage(context.Background(), "docs", offset, 1)
	//		if err != nil {
	//			log.Fatal(err)
	//		}
	//		for _, entry := range page.Entries {
	//			fmt.Println(entry.Path)
	//			// docs/a.txt
	//			// docs/b.txt
	//		}
	//
	//		// A full page can also be the last page.
	//		if !page.HasMore {
	//			break
	//		}
	//		offset += len(page.Entries)
	//	}
	ListPage(ctx context.Context, p string, offset, limit int) (ListPageResult, error)
}

// CursorPage holds the entries and continuation cursor for one backend page.
// @group GoDoc
type CursorPage = storagecore.CursorPage

// CursorStorage exposes provider-backed pages for immediate children.
// @group GoDoc
type CursorStorage = storagecore.CursorStorage

// Entry represents an item returned by List.
//
// Path is relative to the storage namespace, not an OS-native path.
// Directory-like entries are listing artifacts, not a promise of POSIX-style
// storage semantics.
// @group GoDoc
type Entry = storagecore.Entry

var (
	// ErrNotFound reports that a requested storage path has no backing entry.
	ErrNotFound = storagecore.ErrNotFound
	// ErrConflict reports that an entry changed during an operation.
	ErrConflict = storagecore.ErrConflict
	// ErrForbidden reports an invalid path mutation or unsupported path shape.
	ErrForbidden = storagecore.ErrForbidden
	// ErrUnsupported reports that a valid operation is unavailable for the selected driver.
	ErrUnsupported = storagecore.ErrUnsupported
)

// PaginateEntries returns a clamped page without mutating the caller's entry slice.
// @group Directories
//
// Example: page an in-memory listing
//
//	entries := []storage.Entry{{Path: "a.txt"}, {Path: "b.txt"}, {Path: "c.txt"}}
//	page := storage.PaginateEntries(entries, 1, 1)
//	fmt.Println(page.Entries[0].Path, page.HasMore)
//	// b.txt true
func PaginateEntries(entries []Entry, offset, limit int) ListPageResult {
	return storagecore.PaginateEntries(entries, offset, limit)
}

// DiskName is a typed identifier for configured disks.
// @group GoDoc
type DiskName = storagecore.DiskName

// DriverConfig is implemented by typed driver configs such as localstorage.Config or
// s3storage.Config. It is the public config boundary for Manager and Build.
// @group GoDoc
type DriverConfig interface {
	DriverName() string
	ResolvedConfig() ResolvedConfig
}

// Config defines named disks using typed driver configs.
// @group GoDoc
type Config struct {
	Default DiskName
	Disks   map[DiskName]DriverConfig
}

// ResolvedConfig is the normalized internal config passed to registered drivers.
// Users should prefer typed driver configs and treat this as registry adapter
// glue, not the primary construction API.
// @group GoDoc
type ResolvedConfig = storagecore.ResolvedConfig

// NormalizePath cleans a user path, normalizes separators, and rejects attempts
// to escape the disk root or prefix root.
//
// The empty string and root-like inputs normalize to the logical root.
// @group Paths
//
// Example: normalize a user path
//
//	path, err := storage.NormalizePath(" /avatars//user-1.png ")
//	if err != nil {
//		log.Fatal(err)
//	}
//	fmt.Println(path)
//	// avatars/user-1.png
func NormalizePath(p string) (string, error) {
	return storagecore.NormalizePath(p)
}

// JoinPrefix combines a disk prefix with a path using slash separators.
// @group Paths
//
// Example: join a disk prefix and path
//
//	fmt.Println(storage.JoinPrefix("assets", "logo.svg"))
//	// assets/logo.svg
func JoinPrefix(prefix, p string) string {
	return storagecore.JoinPrefix(prefix, p)
}
