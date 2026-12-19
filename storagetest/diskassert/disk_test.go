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

// reports collects nonfatal diagnostics from several checks on the same disk.
type reports struct {
	testing.TB
	messages []string
}

// Errorf captures failures without interrupting the next check.
func (r *reports) Errorf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

// TestNonfatalAssertions verifies that all three failures reach the test runner in order.
func TestNonfatalAssertions(t *testing.T) {
	disk, err := storage.Build(t.Context(), memorystorage.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(t.Context(), "private", []byte("private")); err != nil {
		t.Fatal(err)
	}
	r := &reports{TB: t}
	d := diskassert.New(r, "files", disk)
	d.AssertExists("missing")
	d.AssertMissing("private")
	d.AssertContent("private", []byte("other"))
	if len(r.messages) != 3 {
		t.Fatalf("got %d reports, want 3", len(r.messages))
	}
	for i, want := range []string{"exists = false", "exists = true", "byte 0"} {
		if !strings.Contains(r.messages[i], want) || strings.Contains(r.messages[i], "private") {
			t.Fatalf("unexpected report %d", i)
		}
	}
}
