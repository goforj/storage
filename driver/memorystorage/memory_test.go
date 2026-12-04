// Package memorystorage_test verifies the public in-memory driver boundary.
package memorystorage_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/goforj/storage/driver/memorystorage"
	"github.com/goforj/storage/storagecore"
)

// TestConfigResolvedConfig verifies memory configuration maps its registry name and prefix.
func TestConfigResolvedConfig(t *testing.T) {
	cfg := memorystorage.Config{Prefix: "sandbox"}
	if got := cfg.DriverName(); got != "memory" {
		t.Fatalf("DriverName = %q", got)
	}
	resolved := cfg.ResolvedConfig()
	if resolved.Driver != "memory" {
		t.Fatalf("Driver = %q", resolved.Driver)
	}
	if resolved.Prefix != "sandbox" {
		t.Fatalf("Prefix = %q", resolved.Prefix)
	}
}

// TestMemoryStorageBuildAndIO verifies construction and independent byte-slice round trips.
func TestMemoryStorageBuildAndIO(t *testing.T) {
	store, err := memorystorage.New(context.Background(), memorystorage.Config{Prefix: "itest"})
	if err != nil {
		t.Fatalf("memorystorage.New: %v", err)
	}
	if err := store.Put(context.Background(), "file.txt", []byte("hello")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := store.Get(context.Background(), "file.txt")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("Get = %q", got)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// TestContextCancellation verifies canceled calls do not mutate or inspect in-memory state.
func TestContextCancellation(t *testing.T) {
	store, err := memorystorage.New(context.Background(), memorystorage.Config{})
	if err != nil {
		t.Fatalf("memorystorage.New: %v", err)
	}
	d := store

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := d.Get(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get error = %v", err)
	}
	if err := d.Put(ctx, "file.txt", []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put error = %v", err)
	}
	if err := d.Delete(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete error = %v", err)
	}
	if _, err := d.Stat(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stat error = %v", err)
	}
	if _, err := d.Exists(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Exists error = %v", err)
	}
	if _, err := d.List(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("List error = %v", err)
	}
	if err := d.Walk(ctx, "", func(storagecore.Entry) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("Walk error = %v", err)
	}
	if err := d.Copy(ctx, "a", "b"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Copy error = %v", err)
	}
	if err := d.Move(ctx, "a", "b"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Move error = %v", err)
	}
	if _, err := d.URL(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("URL error = %v", err)
	}
}

// TestDirectoryStatAndList verifies explicit and implied directories appear with one-level semantics.
func TestDirectoryStatAndList(t *testing.T) {
	store, err := memorystorage.New(context.Background(), memorystorage.Config{})
	if err != nil {
		t.Fatalf("memorystorage.New: %v", err)
	}

	if err := store.Put(context.Background(), "dir/sub/file.txt", []byte("hello")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	entry, err := store.Stat(context.Background(), "dir")
	if err != nil {
		t.Fatalf("Stat dir: %v", err)
	}
	if !entry.IsDir || entry.Path != "dir" {
		t.Fatalf("Stat dir entry = %+v", entry)
	}
	entries, err := store.List(context.Background(), "dir")
	if err != nil {
		t.Fatalf("List dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "dir/sub" || !entries[0].IsDir {
		t.Fatalf("List dir entries = %+v", entries)
	}
}

// TestModTime verifies stored object timestamps are exposed and missing paths fail portably.
func TestModTime(t *testing.T) {
	store, err := memorystorage.New(context.Background(), memorystorage.Config{})
	if err != nil {
		t.Fatalf("memorystorage.New: %v", err)
	}
	if err := store.Put(context.Background(), "file.txt", []byte("hello")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	mt, ok := store.(interface {
		ModTime(context.Context, string) (time.Time, error)
	})
	if !ok {
		t.Fatal("store does not implement ModTime")
	}
	got, err := mt.ModTime(context.Background(), "file.txt")
	if err != nil {
		t.Fatalf("ModTime: %v", err)
	}
	if got.IsZero() {
		t.Fatal("ModTime returned zero")
	}
	if time.Since(got) > time.Minute {
		t.Fatalf("ModTime too old: %v", got)
	}

	if _, err := mt.ModTime(context.Background(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("ModTime missing error = %v", err)
	}
}

// TestMemoryStorageEdgeCases verifies invalid paths, missing objects, and deletion constraints.
func TestMemoryStorageEdgeCases(t *testing.T) {
	store, err := memorystorage.New(context.Background(), memorystorage.Config{Prefix: "pre"})
	if err != nil {
		t.Fatalf("memorystorage.New: %v", err)
	}

	if _, err := memorystorage.New(context.Background(), memorystorage.Config{Prefix: "../bad"}); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("New invalid prefix error = %v", err)
	}
	if _, err := store.Get(context.Background(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Get missing error = %v", err)
	}
	if err := store.Delete(context.Background(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Delete missing error = %v", err)
	}
	if _, err := store.Stat(context.Background(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Stat missing error = %v", err)
	}
	if _, err := store.List(context.Background(), "missing"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("List missing error = %v", err)
	}
	if err := store.Walk(context.Background(), "missing", func(storagecore.Entry) error { return nil }); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Walk missing error = %v", err)
	}
	if _, err := store.URL(context.Background(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("URL missing error = %v", err)
	}
	if err := store.Copy(context.Background(), "missing.txt", "copy.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Copy missing error = %v", err)
	}
	if err := store.Move(context.Background(), "missing.txt", "move.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Move missing error = %v", err)
	}
}

// TestMemoryStorageListWalkCopyMoveURL verifies ordering, relocation, copying, and unsupported links.
func TestMemoryStorageListWalkCopyMoveURL(t *testing.T) {
	store, err := memorystorage.New(context.Background(), memorystorage.Config{})
	if err != nil {
		t.Fatalf("memorystorage.New: %v", err)
	}

	payload := []byte("hello")
	if err := store.Put(context.Background(), "dir/sub/file.txt", payload); err != nil {
		t.Fatalf("Put: %v", err)
	}
	payload[0] = 'x'
	got, err := store.Get(context.Background(), "dir/sub/file.txt")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("Get cloned payload = %q", got)
	}
	got[0] = 'y'
	got2, err := store.Get(context.Background(), "dir/sub/file.txt")
	if err != nil {
		t.Fatalf("Get second: %v", err)
	}
	if string(got2) != "hello" {
		t.Fatalf("Get second payload = %q", got2)
	}

	entries, err := store.List(context.Background(), "dir/sub/file.txt")
	if err == nil || !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("List file error = %v entries=%v", err, entries)
	}

	var walked []string
	stop := errors.New("stop")
	err = store.Walk(context.Background(), "dir", func(entry storagecore.Entry) error {
		walked = append(walked, entry.Path)
		if entry.Path == "dir/sub/file.txt" {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatalf("Walk callback error = %v", err)
	}
	if len(walked) == 0 {
		t.Fatal("Walk returned no entries")
	}

	if err := store.Copy(context.Background(), "dir/sub/file.txt", "copy.txt"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	copyData, err := store.Get(context.Background(), "copy.txt")
	if err != nil || string(copyData) != "hello" {
		t.Fatalf("Get copy = %q err=%v", copyData, err)
	}

	if err := store.Move(context.Background(), "copy.txt", "moved.txt"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if exists, err := store.Exists(context.Background(), "copy.txt"); err != nil || exists {
		t.Fatalf("Exists old copy = %v err=%v", exists, err)
	}

	if _, err := store.URL(context.Background(), "moved.txt"); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("URL moved error = %v", err)
	}
}

// TestMemoryStorageListPage verifies pagination defaults, bounds, and snapshot metadata.
func TestMemoryStorageListPage(t *testing.T) {
	store, err := memorystorage.New(context.Background(), memorystorage.Config{})
	if err != nil {
		t.Fatalf("memorystorage.New: %v", err)
	}
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := store.Put(context.Background(), name, []byte(name)); err != nil {
			t.Fatalf("Put %s: %v", name, err)
		}
	}

	paged, ok := store.(interface {
		ListPage(context.Context, string, int, int) (storagecore.ListPageResult, error)
	})
	if !ok {
		t.Fatal("store does not implement paged listing")
	}

	page, err := paged.ListPage(context.Background(), "", 0, 2)
	if err != nil {
		t.Fatalf("ListPage first: %v", err)
	}
	if !page.HasMore || page.Offset != 0 || page.Limit != 2 {
		t.Fatalf("first page metadata = %+v", page)
	}
	if len(page.Entries) != 2 || page.Entries[0].Path != "a.txt" || page.Entries[1].Path != "b.txt" {
		t.Fatalf("first page entries = %+v", page.Entries)
	}

	page, err = paged.ListPage(context.Background(), "", 2, 2)
	if err != nil {
		t.Fatalf("ListPage second: %v", err)
	}
	if page.HasMore {
		t.Fatalf("second page should not have more: %+v", page)
	}
	if len(page.Entries) != 1 || page.Entries[0].Path != "c.txt" {
		t.Fatalf("second page entries = %+v", page.Entries)
	}
}

// TestMemoryLogicalRootAndSamePathMove verifies root guards and source-validating no-op moves.
func TestMemoryLogicalRootAndSamePathMove(t *testing.T) {
	for _, prefix := range []string{"", "tenant"} {
		t.Run("prefix="+prefix, func(t *testing.T) {
			store, err := memorystorage.New(context.Background(), memorystorage.Config{Prefix: prefix})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			root, err := store.Stat(context.Background(), "")
			if err != nil || !root.IsDir || root.Path != "" {
				t.Fatalf("Stat root = %+v err=%v", root, err)
			}
			if entries, err := store.List(context.Background(), ""); err != nil || len(entries) != 0 {
				t.Fatalf("List root = %+v err=%v", entries, err)
			}
			if err := store.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }); err != nil {
				t.Fatalf("Walk root: %v", err)
			}

			if err := store.Put(context.Background(), "file.txt", []byte("payload")); err != nil {
				t.Fatalf("Put seed: %v", err)
			}
			if err := store.Move(context.Background(), "file.txt", "file.txt"); err != nil {
				t.Fatalf("Move same path: %v", err)
			}
			if data, err := store.Get(context.Background(), "file.txt"); err != nil || string(data) != "payload" {
				t.Fatalf("Get after same-path Move = %q err=%v", data, err)
			}

			for name, err := range map[string]error{
				"put":         store.Put(context.Background(), "", []byte("root")),
				"copy target": store.Copy(context.Background(), "file.txt", ""),
				"move target": store.Move(context.Background(), "file.txt", ""),
				"delete":      store.Delete(context.Background(), ""),
			} {
				if !errors.Is(err, storagecore.ErrForbidden) {
					t.Errorf("%s root error = %v", name, err)
				}
			}
		})
	}
}

// TestMemoryRejectsFileDirectoryCollisions verifies one logical path cannot be both object and directory.
func TestMemoryRejectsFileDirectoryCollisions(t *testing.T) {
	store, err := memorystorage.New(context.Background(), memorystorage.Config{Prefix: "tenant"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := store.MakeDir(context.Background(), "directory"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if err := store.Put(context.Background(), "directory", []byte("payload")); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Put over directory error = %v", err)
	}
	if err := store.Put(context.Background(), "file", []byte("payload")); err != nil {
		t.Fatalf("Put file: %v", err)
	}
	if err := store.MakeDir(context.Background(), "file"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("MakeDir over file error = %v", err)
	}
	if err := store.Put(context.Background(), "file/child", []byte("payload")); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Put below file error = %v", err)
	}
	if err := store.Copy(context.Background(), "file", "directory"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Copy over directory error = %v", err)
	}
	if err := store.Move(context.Background(), "file", "directory"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Move over directory error = %v", err)
	}
}

// TestMemoryWalkOmitsRequestedDirectory verifies Walk reports descendants rather than its root.
func TestMemoryWalkOmitsRequestedDirectory(t *testing.T) {
	store, err := memorystorage.New(context.Background(), memorystorage.Config{Prefix: "tenant"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := store.Put(context.Background(), "a/b/file.txt", []byte("payload")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	var paths []string
	if err := store.Walk(context.Background(), "a/b", func(entry storagecore.Entry) error {
		paths = append(paths, entry.Path)
		return nil
	}); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if slices.Contains(paths, "a") || slices.Contains(paths, "a/b") {
		t.Fatalf("Walk returned its root or an ancestor: %v", paths)
	}
}

// TestMemoryReadStreamKeepsSnapshot checks replacement and cancellation during a read.
func TestMemoryReadStreamKeepsSnapshot(t *testing.T) {
	store, err := memorystorage.New(t.Context(), memorystorage.Config{})
	if err != nil {
		t.Fatal(err)
	}
	stream := store.(interface {
		ReadStream(context.Context, string) (io.ReadCloser, error)
	})
	if _, err := stream.ReadStream(t.Context(), "missing"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("missing stream = %v", err)
	}
	if err := store.Put(t.Context(), "note", []byte("original")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader, err := stream.ReadStream(ctx, "note")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := store.Put(t.Context(), "note", []byte("replacement")); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(reader); err != nil || string(got) != "original" {
		t.Fatalf("snapshot = %q, %v", got, err)
	}
	cancel()
	if _, err := reader.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("read after cancellation = %v", err)
	}
}
