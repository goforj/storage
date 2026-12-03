package localstorage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/goforj/storage/storagecore"
)

// TestLocalConstructors verifies registry identity and required-root validation.
func TestLocalConstructors(t *testing.T) {
	t.Run("new missing remote", func(t *testing.T) {
		_, err := New(context.Background(), Config{})
		if err == nil {
			t.Fatal("New returned nil error")
		}
	})

	t.Run("new success", func(t *testing.T) {
		root := t.TempDir()
		got, err := New(context.Background(), Config{Root: root, Prefix: "pre"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if got == nil {
			t.Fatal("New returned nil storage")
		}
		if err := got.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})
}

// TestWrapLocalError verifies filesystem absence and permission errors retain portable identities.
func TestWrapLocalError(t *testing.T) {
	if err := wrapLocalError(os.ErrNotExist); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := wrapLocalError(os.ErrPermission); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
	if err := wrapLocalError(errors.New("other")); !errors.Is(err, storagecore.ErrForbidden) && !errors.Is(err, storagecore.ErrNotFound) {
		// pass; should be unchanged
	} else {
		t.Fatalf("expected passthrough error")
	}
}

// TestResolvePathAndTraversal verifies logical paths stay beneath the configured root and prefix.
func TestResolvePathAndTraversal(t *testing.T) {
	d := &driver{root: "/tmp/root", prefix: "pre"}
	// valid path
	got, err := d.resolvePath("file.txt")
	if err != nil {
		t.Fatalf("ResolvePath error: %v", err)
	}
	if got == "" {
		t.Fatalf("expected path, got empty")
	}
	// traversal rejection
	if _, err := d.resolvePath("../etc/passwd"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for traversal, got %v", err)
	}
}

// TestLocalURLUnsupported verifies local files do not advertise public links.
func TestLocalURLUnsupported(t *testing.T) {
	d := &driver{}
	if _, err := d.URL(context.Background(), "x"); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
}

// TestLocalModTimeAndUserRelative verifies metadata timestamps and user-relative diagnostics.
func TestLocalModTimeAndUserRelative(t *testing.T) {
	root := t.TempDir()
	d := &driver{root: root, prefix: "pre"}

	target := filepath.Join(root, "pre", "file.txt")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(target, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	mt, err := d.modTime(context.Background(), "file.txt")
	if err != nil {
		t.Fatalf("modTime: %v", err)
	}
	if mt.IsZero() || mt.After(time.Now().UTC().Add(2*time.Second)) {
		t.Fatalf("unexpected modTime %v", mt)
	}

	rel, err := d.userRelative(target)
	if err != nil {
		t.Fatalf("userRelative: %v", err)
	}
	if rel != "file.txt" {
		t.Fatalf("userRelative = %q", rel)
	}
}

// TestLocalContextCancellation verifies canceled calls stop before filesystem access.
func TestLocalContextCancellation(t *testing.T) {
	root := t.TempDir()
	d := &driver{root: root, prefix: "pre"}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := d.Get(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get error = %v", err)
	}
	if err := d.Put(ctx, "file.txt", []byte("hello")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put error = %v", err)
	}
	if err := d.Delete(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete error = %v", err)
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
}

// TestLocalWalkFileAndCallbackError verifies file-root traversal and callback error propagation.
func TestLocalWalkFileAndCallbackError(t *testing.T) {
	root := t.TempDir()
	d := &driver{root: root, prefix: "pre"}

	target := filepath.Join(root, "pre", "file.txt")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(target, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var got storagecore.Entry
	if err := d.Walk(context.Background(), "file.txt", func(entry storagecore.Entry) error {
		got = entry
		return nil
	}); err != nil {
		t.Fatalf("Walk file: %v", err)
	}
	if got.Path != "file.txt" || got.IsDir {
		t.Fatalf("Walk file entry = %+v", got)
	}

	want := errors.New("stop")
	err := d.Walk(context.Background(), "", func(storagecore.Entry) error { return want })
	if !errors.Is(err, want) {
		t.Fatalf("Walk callback error = %v", err)
	}
}
