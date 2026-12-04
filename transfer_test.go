package storage

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/goforj/storage/storagecore"
)

type writeStreamDisk struct {
	stubFS
	write func(context.Context, string, io.Reader) error
}

// WriteStream records the destination and consumes the source in the test.
func (d writeStreamDisk) WriteStream(ctx context.Context, path string, src io.Reader) error {
	return d.write(ctx, path, src)
}

// TestCopyFile streams into the named destination and closes the source on every write outcome.
func TestCopyFile(t *testing.T) {
	writeErr := errors.New("destination failed")
	closeErr := errors.New("source close failed")
	for _, tc := range []struct {
		name               string
		writeErr, closeErr error
	}{
		{name: "success"},
		{name: "write fails", writeErr: writeErr},
		{name: "close fails after successful write", closeErr: closeErr},
		{name: "both fail", writeErr: writeErr, closeErr: closeErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			reader := &observedReader{Reader: strings.NewReader("report"), closeErr: tc.closeErr}
			src := streamDisk{open: func(gotCtx context.Context, path string) (io.ReadCloser, error) {
				if gotCtx != ctx || path != "source" {
					t.Fatalf("open %q with context %v", path, gotCtx)
				}
				return reader, nil
			}}
			dst := writeStreamDisk{write: func(gotCtx context.Context, path string, from io.Reader) error {
				if gotCtx != ctx || path != "destination" || from != reader {
					t.Fatalf("write %q with unexpected stream or context", path)
				}
				n, err := io.Copy(io.Discard, from)
				if n != 6 || err != nil {
					t.Fatalf("read %d bytes: %v", n, err)
				}
				return tc.writeErr
			}}
			err := CopyFile(ctx, src, "source", dst, "destination")
			if !reader.closed || (err == nil) != (tc.writeErr == nil && tc.closeErr == nil) ||
				tc.writeErr != nil && !errors.Is(err, tc.writeErr) || tc.closeErr != nil && !errors.Is(err, tc.closeErr) {
				t.Fatalf("copy: %v, closed: %t", err, reader.closed)
			}
		})
	}
}

// TestCopyFileValidation checks that invalid operations avoid unnecessary stream work.
func TestCopyFileValidation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := CopyFile(ctx, stubFS{}, "source", stubFS{}, "destination"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled copy: %v", err)
	}
	src := streamDisk{open: func(context.Context, string) (io.ReadCloser, error) {
		t.Fatal("opened source before checking destination")
		return nil, nil
	}}
	if err := CopyFile(t.Context(), src, "source", stubFS{}, "destination"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported destination: %v", err)
	}
	dst := writeStreamDisk{write: func(context.Context, string, io.Reader) error {
		t.Fatal("wrote destination after source failed")
		return nil
	}}
	if err := CopyFile(t.Context(), stubFS{}, "source", dst, "destination"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported source: %v", err)
	}
}

type nativeCopyDisk struct {
	writeStreamDisk
	copy func(context.Context, storagecore.Storage, string, string) (bool, error)
}

// CopyFileFrom exposes a test provider's fast copy path.
func (d nativeCopyDisk) CopyFileFrom(ctx context.Context, source storagecore.Storage, srcPath, dstPath string) (bool, error) {
	return d.copy(ctx, source, srcPath, dstPath)
}

// TestCopyFileUsesNativeCopy checks that only a declined copy falls back to streaming.
func TestCopyFileUsesNativeCopy(t *testing.T) {
	conflict := errors.New("source revision changed")
	for _, tc := range []struct {
		name       string
		copied     bool
		nativeErr  error
		wantStream bool
	}{
		{name: "native success", copied: true},
		{name: "native error", nativeErr: conflict},
		{name: "declines native copy", wantStream: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			opened := false
			source := streamDisk{open: func(context.Context, string) (io.ReadCloser, error) {
				opened = true
				return io.NopCloser(strings.NewReader("contents")), nil
			}}
			dest := nativeCopyDisk{
				writeStreamDisk: writeStreamDisk{write: func(_ context.Context, _ string, r io.Reader) error {
					_, err := io.Copy(io.Discard, r)
					return err
				}},
				copy: func(gotCtx context.Context, gotSource storagecore.Storage, srcPath, dstPath string) (bool, error) {
					if gotCtx != ctx || srcPath != "src" || dstPath != "dst" {
						t.Fatalf("native copy received unexpected arguments: %q to %q", srcPath, dstPath)
					}
					if _, ok := gotSource.(streamDisk); !ok {
						t.Fatalf("native copy received %T", gotSource)
					}
					return tc.copied, tc.nativeErr
				},
			}
			err := CopyFile(ctx, source, "src", dest, "dst")
			if !errors.Is(err, tc.nativeErr) || opened != tc.wantStream {
				t.Fatalf("copy = %v, stream opened = %v", err, opened)
			}
		})
	}
}
