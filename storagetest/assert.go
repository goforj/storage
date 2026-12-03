package storagetest

import (
	"bytes"
	"testing"

	"github.com/goforj/storage"
)

// AssertExists reports a failure if path is absent from the disk.
func AssertExists(t testing.TB, disk storage.Storage, path string) {
	t.Helper()
	exists, err := disk.Exists(t.Context(), path)
	if err != nil {
		t.Errorf("stat %q: %v", path, err)
	} else if !exists {
		t.Errorf("expected %q to exist", path)
	}
}

// AssertMissing reports a failure if path is present on the disk.
func AssertMissing(t testing.TB, disk storage.Storage, path string) {
	t.Helper()
	exists, err := disk.Exists(t.Context(), path)
	if err != nil {
		t.Errorf("stat %q: %v", path, err)
	} else if exists {
		t.Errorf("expected %q to be absent", path)
	}
}

// AssertContents reports a failure if path cannot be read or contains different bytes.
func AssertContents(t testing.TB, disk storage.Storage, path string, want []byte) {
	t.Helper()
	got, err := disk.Get(t.Context(), path)
	if err != nil {
		t.Errorf("read %q: %v", path, err)
	} else if !bytes.Equal(got, want) {
		t.Errorf("contents of %q = %.120q, want %.120q", path, got, want)
	}
}
