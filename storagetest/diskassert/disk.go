// Package diskassert checks a storage disk without importing emulator or cloud clients.
// Failures identify the disk and operation but omit paths, contents and driver error text.
package diskassert

import (
	"bytes"
	"testing"

	"goforj.dev/storage"
)

// Disk binds one disk and its diagnostic name to the current test.
type Disk struct {
	t    testing.TB
	name string
	disk storage.Storage
}

// New checks the supplied disk without taking over its lifetime.
func New(t testing.TB, name string, disk storage.Storage) Disk {
	return Disk{t: t, name: name, disk: disk}
}

// RequireExists stops the test if the file cannot be found.
func (d Disk) RequireExists(path string) Disk {
	d.t.Helper()
	d.presence(path, true, d.t.Fatalf)
	return d
}

// RequireMissing stops the test if the file exists or the lookup fails.
func (d Disk) RequireMissing(path string) Disk {
	d.t.Helper()
	d.presence(path, false, d.t.Fatalf)
	return d
}

// RequireContent stops the test unless the complete file matches want.
func (d Disk) RequireContent(path string, want []byte) Disk {
	d.t.Helper()
	d.content(path, want, d.t.Fatalf)
	return d
}

// AssertExists reports a missing file and lets the test continue.
func (d Disk) AssertExists(path string) {
	d.t.Helper()
	d.presence(path, true, d.t.Errorf)
}

// AssertMissing reports a present file or lookup error and lets the test continue.
func (d Disk) AssertMissing(path string) {
	d.t.Helper()
	d.presence(path, false, d.t.Errorf)
}

// AssertContent reports a read failure or byte mismatch and lets the test continue.
func (d Disk) AssertContent(path string, want []byte) {
	d.t.Helper()
	d.content(path, want, d.t.Errorf)
}

// presence distinguishes a driver failure from an absent file.
func (d Disk) presence(path string, want bool, report func(string, ...any)) {
	d.t.Helper()
	got, err := d.disk.Exists(d.t.Context(), path)
	if err != nil {
		report("disk %q existence check failed (%T)", d.name, err)
	} else if got != want {
		report("disk %q file exists = %t, want %t", d.name, got, want)
	}
}

// content reports the first differing offset without including object data.
func (d Disk) content(path string, want []byte, report func(string, ...any)) {
	d.t.Helper()
	got, err := d.disk.Get(d.t.Context(), path)
	if err != nil {
		report("disk %q read failed (%T)", d.name, err)
	} else if !bytes.Equal(got, want) {
		i := 0
		for i < min(len(got), len(want)) && got[i] == want[i] {
			i++
		}
		report("disk %q contents differ at byte %d (got %d bytes, want %d)", d.name, i, len(got), len(want))
	}
}
