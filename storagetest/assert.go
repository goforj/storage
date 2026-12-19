package storagetest

import (
	"testing"

	"goforj.dev/storage"
	"goforj.dev/storage/storagetest/diskassert"
)

// AssertExists reports a failure if path is absent from the disk.
func AssertExists(t testing.TB, disk storage.Storage, path string) {
	t.Helper()
	diskassert.New(t, "default", disk).AssertExists(path)
}

// AssertMissing reports a failure if path is present on the disk.
func AssertMissing(t testing.TB, disk storage.Storage, path string) {
	t.Helper()
	diskassert.New(t, "default", disk).AssertMissing(path)
}

// AssertContents reports a read failure or mismatch without including paths or file contents.
func AssertContents(t testing.TB, disk storage.Storage, path string, want []byte) {
	t.Helper()
	diskassert.New(t, "default", disk).AssertContent(path, want)
}
