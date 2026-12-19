package storagetest

import (
	"fmt"
	"strings"
	"testing"

	"goforj.dev/storage"
)

type recordingTest struct {
	testing.TB
	errors []string
}

// Errorf records assertion failures without failing the enclosing test.
func (t *recordingTest) Errorf(format string, args ...any) {
	t.errors = append(t.errors, fmt.Sprintf(format, args...))
}

// TestAssertions verifies both outcomes and distinguishes backend errors from missing files.
func TestAssertions(t *testing.T) {
	disk := Fake(t)
	if err := disk.Put(t.Context(), "report.txt", []byte("ready")); err != nil {
		t.Fatal(err)
	}
	AssertExists(t, disk, "report.txt")
	AssertMissing(t, disk, "missing.txt")
	AssertContents(t, disk, "report.txt", []byte("ready"))

	for _, tc := range []struct {
		name, want string
		assert     func(testing.TB, storage.Storage)
	}{
		{"absent", "exists = false, want true", func(t testing.TB, disk storage.Storage) { AssertExists(t, disk, "missing.txt") }},
		{"present", "exists = true, want false", func(t testing.TB, disk storage.Storage) { AssertMissing(t, disk, "report.txt") }},
		{"wrong bytes", "want", func(t testing.TB, disk storage.Storage) { AssertContents(t, disk, "report.txt", []byte("other")) }},
		{"unreadable", "read", func(t testing.TB, disk storage.Storage) { AssertContents(t, disk, "missing.txt", nil) }},
		{"exists fails", "existence check failed", func(t testing.TB, disk storage.Storage) { AssertExists(t, disk, "../outside") }},
		{"missing fails", "existence check failed", func(t testing.TB, disk storage.Storage) { AssertMissing(t, disk, "../outside") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recording := &recordingTest{TB: t}
			tc.assert(recording, disk)
			if len(recording.errors) != 1 || !strings.Contains(recording.errors[0], tc.want) {
				t.Fatalf("unexpected assertion failures: %v", recording.errors)
			}
		})
	}
}

// TestAssertContentsReportsMismatch locates differences without disclosing file contents.
func TestAssertContentsReportsMismatch(t *testing.T) {
	disk := Fake(t)
	prefix := strings.Repeat("a", 128)
	if err := disk.Put(t.Context(), "report.txt", []byte(prefix+"actual")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{prefix + "expected", prefix} {
		recording := &recordingTest{TB: t}
		AssertContents(recording, disk, "report.txt", []byte(want))
		if len(recording.errors) != 1 || !strings.Contains(recording.errors[0], "byte 128") || strings.Contains(recording.errors[0], "actual") || strings.Contains(recording.errors[0], "report.txt") {
			t.Fatalf("unexpected assertion failures: %v", recording.errors)
		}
	}
}
