package storagetest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/goforj/storage"
)

// RunStorageContractTests executes the shared contract against any Storage implementation.
func RunStorageContractTests(t *testing.T, fsys storage.Storage) {
	t.Helper()

	t.Run("put-get-exists-delete", func(t *testing.T) {
		path := "dir1/file.txt"
		payload := []byte("hello world")

		requireNoError(t, fsys.Put(context.Background(), path, payload), "Put")

		exists, err := fsys.Exists(context.Background(), path)
		requireNoError(t, err, "Exists")
		requireTrue(t, exists, "Exists: expected true")

		got, err := fsys.Get(context.Background(), path)
		requireNoError(t, err, "Get")
		requireEqual(t, string(payload), string(got), "Get")

		requireNoError(t, fsys.Delete(context.Background(), path), "Delete")

		exists, err = fsys.Exists(context.Background(), path)
		requireNoError(t, err, "Exists after delete")
		requireFalse(t, exists, "Exists after delete: expected false")
	})

	t.Run("make-dir", func(t *testing.T) {
		dirPath := "mkdir/nested"
		requireNoError(t, fsys.MakeDir(context.Background(), dirPath), "MakeDir")

		entry, err := fsys.Stat(context.Background(), dirPath)
		requireNoError(t, err, "Stat dir")
		requireEqual(t, dirPath, entry.Path, "Stat dir path")
		requireTrue(t, entry.IsDir, "Stat dir should be a directory")

		entries, err := fsys.List(context.Background(), "mkdir")
		requireNoError(t, err, "List mkdir")
		paths := extractPaths(entries)
		requireContains(t, paths, dirPath, "List mkdir should include nested dir")

		requireNoError(t, fsys.Put(context.Background(), dirPath+"/file.txt", []byte("hello")), "Put inside created dir")
	})

	t.Run("stat", func(t *testing.T) {
		path := "stat/file.txt"
		payload := []byte("hello world")

		requireNoError(t, fsys.Put(context.Background(), path, payload), "Put")

		entry, err := fsys.Stat(context.Background(), path)
		requireNoError(t, err, "Stat")
		requireEqual(t, path, entry.Path, "Stat path")
		requireEqual(t, int64(len(payload)), entry.Size, "Stat size")
		requireFalse(t, entry.IsDir, "Stat: expected object entry")
	})

	t.Run("listing-and-prefix", func(t *testing.T) {
		files := []string{
			"folder1/fileA.txt",
			"folder1/sub/fileB.txt",
			"folder2/fileC.txt",
		}
		for _, f := range files {
			requireNoError(t, fsys.Put(context.Background(), f, []byte(f)), "Put "+f)
		}

		rootEntries, err := fsys.List(context.Background(), "")
		requireNoError(t, err, "List root")
		paths := extractPaths(rootEntries)
		expectRoot := []string{"folder1", "folder2"}
		for _, expect := range expectRoot {
			requireContains(t, paths, expect, "List root")
		}

		subEntries, err := fsys.List(context.Background(), "folder1")
		requireNoError(t, err, "List folder1")
		subPaths := extractPaths(subEntries)
		expectSub := []string{"folder1/fileA.txt", "folder1/sub"}
		for _, expect := range expectSub {
			requireContains(t, subPaths, expect, "List folder1")
		}
	})

	t.Run("paged-listing", func(t *testing.T) {
		paged, ok := fsys.(storage.PagedStorage)
		if !ok {
			t.Skip("PagedStorage not supported; skipping")
		}
		files := []string{
			"page/a.txt",
			"page/b.txt",
			"page/c.txt",
		}
		for _, f := range files {
			requireNoError(t, fsys.Put(context.Background(), f, []byte(f)), "Put "+f)
		}

		first, err := paged.ListPage(context.Background(), "page", 0, 2)
		if errors.Is(err, storage.ErrUnsupported) {
			t.Skip("PagedStorage not supported; skipping")
		}
		requireNoError(t, err, "ListPage first")
		requireTrue(t, first.HasMore, "first page should have more")
		requireEqual(t, 0, first.Offset, "first page offset")
		requireEqual(t, 2, first.Limit, "first page limit")
		if got := extractPaths(first.Entries); !slices.Equal(got, []string{"page/a.txt", "page/b.txt"}) {
			t.Fatalf("first page entries: expected %v got %v", []string{"page/a.txt", "page/b.txt"}, got)
		}

		second, err := paged.ListPage(context.Background(), "page", 2, 2)
		requireNoError(t, err, "ListPage second")
		requireFalse(t, second.HasMore, "second page should not have more")
		if got := extractPaths(second.Entries); !slices.Equal(got, []string{"page/c.txt"}) {
			t.Fatalf("second page entries: expected %v got %v", []string{"page/c.txt"}, got)
		}
	})

	t.Run("walk", func(t *testing.T) {
		// Seed a small tree that exercises both nested objects and prefixes.
		files := []string{
			"folder1/fileA.txt",
			"folder1/sub/fileB.txt",
			"folder2/fileC.txt",
		}
		for _, f := range files {
			requireNoError(t, fsys.Put(context.Background(), f, []byte(f)), "Put "+f)
		}

		var walked []string
		if err := fsys.Walk(context.Background(), "", func(entry storage.Entry) error {
			walked = append(walked, entry.Path)
			return nil
		}); err != nil {
			if errors.Is(err, storage.ErrUnsupported) {
				t.Skip("Walk not supported; skipping")
			}
			t.Fatalf("Walk: %v", err)
		}
		for _, expect := range files {
			requireContains(t, walked, expect, "Walk")
		}
	})

	t.Run("walk-order-and-path-identity", func(t *testing.T) {
		files := []string{"walk-order/a/item.txt", "walk-order/a.txt", "walk-order/b with space.txt"}
		for _, name := range files {
			requireNoError(t, fsys.Put(context.Background(), name, []byte(name)), "Put "+name)
		}

		var first []string
		err := fsys.Walk(context.Background(), "walk-order", func(entry storage.Entry) error {
			first = append(first, entry.Path)
			if !entry.IsDir {
				data, err := fsys.Get(context.Background(), entry.Path)
				requireNoError(t, err, "Get walked entry")
				requireEqual(t, entry.Path, string(data), "walked entry round trip")
			}
			return nil
		})
		if errors.Is(err, storage.ErrUnsupported) {
			t.Skip("Walk not supported")
		}
		requireNoError(t, err, "Walk")
		for _, name := range files {
			requireContains(t, first, name, "Walk")
		}

		var repeated []string
		requireNoError(t, fsys.Walk(context.Background(), "walk-order", func(entry storage.Entry) error {
			repeated = append(repeated, entry.Path)
			return nil
		}), "repeat Walk")
		if !slices.Equal(first, repeated) {
			t.Fatalf("Walk order changed for an unchanged tree: %v then %v", first, repeated)
		}
	})

	t.Run("count-files", func(t *testing.T) {
		files := []string{
			"count/root.txt",
			"count/nested/one.txt",
			"count/nested/two.txt",
		}
		requireNoError(t, fsys.MakeDir(context.Background(), "count/empty"), "MakeDir empty")
		for _, f := range files {
			requireNoError(t, fsys.Put(context.Background(), f, []byte(f)), "Put "+f)
		}

		total, err := storage.CountFiles(context.Background(), fsys, "count")
		if err != nil {
			if errors.Is(err, storage.ErrUnsupported) {
				t.Skip("Walk not supported; skipping")
			}
			t.Fatalf("CountFiles: %v", err)
		}
		requireEqual(t, 3, total, "CountFiles count")

		total, err = storage.CountFiles(context.Background(), fsys, "count/nested")
		if err != nil {
			t.Fatalf("CountFiles: %v", err)
		}
		requireEqual(t, 2, total, "CountFiles nested count")
	})

	t.Run("copy", func(t *testing.T) {
		src := "copy/source.txt"
		dst := "copy/dest.txt"
		payload := []byte("copied")

		requireNoError(t, fsys.Put(context.Background(), src, payload), "Put")
		requireNoError(t, fsys.Copy(context.Background(), src, dst), "Copy")

		got, err := fsys.Get(context.Background(), dst)
		requireNoError(t, err, "Get copied object")
		requireEqual(t, string(payload), string(got), "Get copied object")

		exists, err := fsys.Exists(context.Background(), src)
		requireNoError(t, err, "Exists source after copy")
		requireTrue(t, exists, "Exists source after copy: expected true")
	})

	t.Run("move", func(t *testing.T) {
		src := "move/source.txt"
		dst := "move/dest.txt"
		payload := []byte("moved")

		requireNoError(t, fsys.Put(context.Background(), src, payload), "Put")
		requireNoError(t, fsys.Move(context.Background(), src, dst), "Move")

		exists, err := fsys.Exists(context.Background(), src)
		requireNoError(t, err, "Exists source after move")
		requireFalse(t, exists, "Exists source after move: expected false")

		got, err := fsys.Get(context.Background(), dst)
		requireNoError(t, err, "Get moved object")
		requireEqual(t, string(payload), string(got), "Get moved object")
	})

	t.Run("move-directory", func(t *testing.T) {
		requireNoError(t, fsys.MakeDir(context.Background(), "move-dir/source/nested"), "MakeDir source")
		requireNoError(t, fsys.Put(context.Background(), "move-dir/source/nested/file.txt", []byte("tree")), "Put tree file")

		requireNoError(t, fsys.Move(context.Background(), "move-dir/source", "move-dir/destination"), "Move directory")

		exists, err := fsys.Exists(context.Background(), "move-dir/source/nested/file.txt")
		requireNoError(t, err, "Exists source file after directory move")
		requireFalse(t, exists, "Exists source file after directory move: expected false")

		entry, err := fsys.Stat(context.Background(), "move-dir/destination")
		requireNoError(t, err, "Stat destination directory")
		requireTrue(t, entry.IsDir, "Stat destination directory should be a directory")

		got, err := fsys.Get(context.Background(), "move-dir/destination/nested/file.txt")
		requireNoError(t, err, "Get moved directory file")
		requireEqual(t, "tree", string(got), "Get moved directory file")
	})

	t.Run("url-behavior", func(t *testing.T) {
		path := "url/file.txt"
		requireNoError(t, fsys.Put(context.Background(), path, []byte("url")), "Put")
		url, err := fsys.URL(context.Background(), path)
		if err != nil {
			if !errors.Is(err, storage.ErrUnsupported) {
				t.Fatalf("URL unexpected error: %v", err)
			}
			return
		}
		requireTrue(t, url != "", "URL returned empty string")
	})

	t.Run("error-classification", func(t *testing.T) {
		_, err := fsys.Get(context.Background(), "missing/file.txt")
		requireErrorIs(t, err, storage.ErrNotFound, "expected ErrNotFound wrapping")

		err = fsys.Put(context.Background(), "../escape.txt", []byte("nope"))
		requireErrorIs(t, err, storage.ErrForbidden, "expected ErrForbidden for path traversal")
	})

	t.Run("context-handling", func(t *testing.T) {
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := fsys.Get(canceled, "ctx/file.txt"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Get error = %v, want context.Canceled", err)
		}
		if err := fsys.Put(canceled, "ctx/file.txt", []byte("x")); !errors.Is(err, context.Canceled) {
			t.Fatalf("Put error = %v, want context.Canceled", err)
		}
		if err := fsys.MakeDir(canceled, "ctx/dir"); !errors.Is(err, context.Canceled) {
			t.Fatalf("MakeDir error = %v, want context.Canceled", err)
		}
		if err := fsys.Delete(canceled, "ctx/file.txt"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Delete error = %v, want context.Canceled", err)
		}
		if _, err := fsys.Stat(canceled, "ctx/file.txt"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Stat error = %v, want context.Canceled", err)
		}
		if _, err := fsys.Exists(canceled, "ctx/file.txt"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Exists error = %v, want context.Canceled", err)
		}
		if _, err := fsys.List(canceled, "ctx"); !errors.Is(err, context.Canceled) {
			t.Fatalf("List error = %v, want context.Canceled", err)
		}
		if paged, ok := fsys.(storage.PagedStorage); ok {
			if _, err := paged.ListPage(canceled, "ctx", 0, 2); !errors.Is(err, context.Canceled) {
				t.Fatalf("ListPage error = %v, want context.Canceled", err)
			}
		}
		if err := fsys.Walk(canceled, "ctx", func(storage.Entry) error { return nil }); !errors.Is(err, context.Canceled) {
			t.Fatalf("Walk error = %v, want context.Canceled", err)
		}
		if _, err := storage.CountFiles(canceled, fsys, "ctx"); !errors.Is(err, context.Canceled) {
			t.Fatalf("CountFiles error = %v, want context.Canceled", err)
		}
		if err := fsys.Copy(canceled, "ctx/file.txt", "ctx/file-copy.txt"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Copy error = %v, want context.Canceled", err)
		}
		if err := fsys.Move(canceled, "ctx/file.txt", "ctx/file-move.txt"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Move error = %v, want context.Canceled", err)
		}
		if _, err := fsys.URL(canceled, "ctx/file.txt"); !errors.Is(err, context.Canceled) {
			t.Fatalf("URL error = %v, want context.Canceled", err)
		}

		live := t.Context()
		const path = "ctx/live.txt"
		requireNoError(t, fsys.Put(live, path, []byte("live")), "Put after cancellation")
		got, err := fsys.Get(live, path)
		requireNoError(t, err, "Get after cancellation")
		requireEqual(t, "live", string(got), "disk remains usable after cancellation")
		requireNoError(t, fsys.Delete(live, path), "Delete after cancellation")
	})

	t.Run("modtime", func(t *testing.T) {
		mt, ok := fsys.(interface {
			ModTime(context.Context, string) (time.Time, error)
		})
		if !ok {
			t.Skip("ModTime not supported; skipping")
		}

		now := time.Now().UTC()
		path := "modtime/file.txt"
		requireNoError(t, fsys.Put(context.Background(), path, []byte("modtime")), "Put")
		ts, err := mt.ModTime(context.Background(), path)
		requireNoError(t, err, "ModTime")
		if delta := ts.Sub(now); delta < -2*time.Second || delta > 2*time.Second {
			t.Fatalf("modtime out of expected range: got %v, now %v", ts, now)
		}
	})
}

// extractPaths projects entries to paths while preserving backend list order.
func extractPaths(entries []storage.Entry) []string {
	paths := make([]string, 0, len(entries))
	for _, e := range entries {
		paths = append(paths, e.Path)
	}
	return paths
}

// requireNoError fails the active contract case with operation context when err is non-nil.
func requireNoError(t *testing.T, err error, msg string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", msg, err)
	}
}

// requireTrue fails the active contract case when its required condition is false.
func requireTrue(t *testing.T, cond bool, msg string) {
	t.Helper()
	if !cond {
		t.Fatal(msg)
	}
}

// requireFalse fails the active contract case when its forbidden condition is true.
func requireFalse(t *testing.T, cond bool, msg string) {
	t.Helper()
	if cond {
		t.Fatal(msg)
	}
}

// requireEqual reports comparable contract values with their operation context.
func requireEqual[T comparable](t *testing.T, want, got T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: expected %v got %v", msg, want, got)
	}
}

// requireContains verifies that a backend listing includes the required path.
func requireContains(t *testing.T, values []string, want string, msg string) {
	t.Helper()
	if !slices.Contains(values, want) {
		t.Fatalf("%s missing %q; got %v", msg, want, values)
	}
}

// requireErrorIs verifies that a backend failure preserves the required sentinel classification.
func requireErrorIs(t *testing.T, err error, target error, msg string) {
	t.Helper()
	if err == nil || !errors.Is(err, target) {
		t.Fatalf("%s, got: %v", msg, err)
	}
}
