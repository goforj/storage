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
		t.Errorf("check existence of %q: %v", path, err)
	} else if !exists {
		t.Errorf("expected %q to exist", path)
	}
}

// AssertMissing reports a failure if path is present on the disk.
func AssertMissing(t testing.TB, disk storage.Storage, path string) {
	t.Helper()
	exists, err := disk.Exists(t.Context(), path)
	if err != nil {
		t.Errorf("check existence of %q: %v", path, err)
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
		offset := mismatchOffset(got, want)
		t.Errorf("contents of %q differ at byte %d: got %.16q (%d bytes total), want %.16q (%d bytes total)",
			path, offset, got[offset:], len(got), want[offset:], len(want))
	}
}

// mismatchOffset returns the first differing byte or the end of the shorter input.
func mismatchOffset(got, want []byte) int {
	end := min(len(got), len(want))
	for i := range end {
		if got[i] != want[i] {
			return i
		}
	}
	return end
}
