package localstorage

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/goforj/storage/storagecore"
)

// TestLocalStreamRoundTrip verifies streaming and buffered operations share the same namespace.
func TestLocalStreamRoundTrip(t *testing.T) {
	root := t.TempDir()
	disk, err := New(t.Context(), Config{Root: root, Prefix: "sandbox"})
	if err != nil {
		t.Fatal(err)
	}
	local := disk.(*driver)
	if err := local.WriteStream(t.Context(), "notes/report.txt", strings.NewReader("streamed")); err != nil {
		t.Fatal(err)
	}
	data, err := disk.Get(t.Context(), "notes/report.txt")
	if err != nil || string(data) != "streamed" {
		t.Fatalf("Get = %q, %v", data, err)
	}
	stream, err := local.ReadStream(t.Context(), "notes/report.txt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	if _, err := io.ReadFull(stream, make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Read(make([]byte, 3)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Read after Close: %v", err)
	}
	if _, err := local.ReadStream(t.Context(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("ReadStream missing: %v", err)
	}
}

// TestLocalStreamFailedReplacement verifies cancellation and source errors preserve the existing file.
func TestLocalStreamFailedReplacement(t *testing.T) {
	root := t.TempDir()
	disk, err := New(t.Context(), Config{Root: root, BufferedWrites: true})
	if err != nil {
		t.Fatal(err)
	}
	local := disk.(*driver)
	const name = "report.txt"
	if err := disk.Put(t.Context(), name, []byte("original")); err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("source failed")
	if err := local.WriteStream(t.Context(), name, io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(wantErr))); !errors.Is(err, wantErr) {
		t.Fatalf("WriteStream source failure: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	stream, err := local.ReadStream(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	if err := local.WriteStream(ctx, name, cancelingStream{cancel: cancel}); !errors.Is(err, context.Canceled) {
		t.Fatalf("WriteStream cancellation: %v", err)
	}
	if _, err := io.Copy(io.Discard, stream); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReadStream cancellation: %v", err)
	}
	if err := local.WriteStream(t.Context(), name, nil); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("WriteStream nil reader: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, name))
	if err != nil || string(got) != "original" {
		t.Fatalf("destination after failure = %q, %v", got, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatalf("disk entries after failed writes = %v, %v", entries, err)
	}
}

type cancelingStream struct {
	cancel context.CancelFunc
}

// Read cancels the operation after supplying the first chunk.
func (r cancelingStream) Read(p []byte) (int, error) {
	r.cancel()
	return copy(p, "partial"), io.EOF
}
