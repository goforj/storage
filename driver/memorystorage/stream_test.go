package memorystorage_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/goforj/storage/driver/memorystorage"
	"github.com/goforj/storage/storagecore"
)

type readerFunc func([]byte) (int, error)

// Read lets the test inspect state while the write is consuming its input.
func (read readerFunc) Read(p []byte) (int, error) { return read(p) }

// TestWriteStream verifies that EOF publishes the replacement and failures preserve the old file.
func TestWriteStream(t *testing.T) {
	disk, err := memorystorage.New(t.Context(), memorystorage.Config{Prefix: "test"})
	if err != nil {
		t.Fatal(err)
	}
	writer := disk.(interface {
		WriteStream(context.Context, string, io.Reader) error
	})
	const name = "example.txt"
	if err := disk.Put(t.Context(), name, []byte("old")); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		got, err := disk.Get(t.Context(), name)
		if err != nil || string(got) != want {
			t.Fatalf("contents = %q, %v, want %q", got, err, want)
		}
	}

	failed := errors.New("source stopped")
	broken := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(failed))
	if err := writer.WriteStream(t.Context(), name, broken); !errors.Is(err, failed) {
		t.Fatalf("write from failed input = %v", err)
	}
	check("old")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := readerFunc(func(p []byte) (int, error) {
		check("old")
		cancel()
		return copy(p, "partial"), io.EOF
	})
	if err := writer.WriteStream(ctx, name, canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("write canceled at EOF = %v", err)
	}
	check("old")
	if err := writer.WriteStream(ctx, name, strings.NewReader("new")); !errors.Is(err, context.Canceled) {
		t.Fatalf("write with canceled context = %v", err)
	}
	if err := writer.WriteStream(t.Context(), name, strings.NewReader("new")); err != nil {
		t.Fatal(err)
	}
	check("new")
}

// TestWriteStreamRejectsInvalidInputs checks invalid destinations and missing input before reading.
func TestWriteStreamRejectsInvalidInputs(t *testing.T) {
	disk, err := memorystorage.New(t.Context(), memorystorage.Config{})
	if err != nil {
		t.Fatal(err)
	}
	writer := disk.(interface {
		WriteStream(context.Context, string, io.Reader) error
	})
	if err := writer.WriteStream(t.Context(), "file", nil); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("nil input = %v", err)
	}
	for _, path := range []string{"", "../outside"} {
		err := writer.WriteStream(t.Context(), path, readerFunc(func([]byte) (int, error) {
			t.Fatalf("read input for invalid path %q", path)
			return 0, io.EOF
		}))
		if !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("invalid path %q: %v", path, err)
		}
	}
}
