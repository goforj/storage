// Package diskassert_test exercises the public checks on a memory disk.
package diskassert_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"goforj.dev/storage"
	"goforj.dev/storage/driver/memorystorage"
	"goforj.dev/storage/storagetest/diskassert"
)

// capture records a fatal failure in the calling goroutine.
type capture struct{ testing.TB }

// Fatalf interrupts the check so the test can inspect its message.
func (capture) Fatalf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }

// TestRequirements covers empty files, missing files and redacted diagnostics.
func TestRequirements(t *testing.T) {
	disk, err := storage.Build(context.Background(), memorystorage.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(t.Context(), "private", []byte("private")); err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(t.Context(), "empty", []byte{}); err != nil {
		t.Fatal(err)
	}
	diskassert.New(t, "files", disk).RequireExists("private").RequireContent("empty", nil).RequireMissing("other")
	for _, tc := range []struct {
		name, want string
		check      func(diskassert.Disk)
	}{
		{"missing", "exists = false", func(d diskassert.Disk) { d.RequireExists("other") }},
		{"present", "exists = true", func(d diskassert.Disk) { d.RequireMissing("private") }},
		{"failed lookup", "existence check failed", func(d diskassert.Disk) { d.RequireMissing("../private") }},
		{"read", "read failed", func(d diskassert.Disk) { d.RequireContent("other", nil) }},
		{"short", "byte 3", func(d diskassert.Disk) { d.RequireContent("private", []byte("pri")) }},
		{"long", "byte 7", func(d diskassert.Disk) { d.RequireContent("private", []byte("privates")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				message, ok := recover().(string)
				if !ok || !strings.Contains(message, tc.want) || strings.Contains(message, "private") {
					t.Fatal("unexpected failure diagnostic", message)
				}
			}()
			tc.check(diskassert.New(capture{t}, "files", disk))
		})
	}
}
