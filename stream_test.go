package storage

import (
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"testing/iotest"
)

type streamDisk struct {
	stubFS
	open func(context.Context, string) (io.ReadCloser, error)
}

// ReadStream delegates to the test's reader factory.
func (d streamDisk) ReadStream(ctx context.Context, path string) (io.ReadCloser, error) {
	return d.open(ctx, path)
}

type observedReader struct {
	io.Reader
	bytesRead int
	closed    bool
	closeErr  error
}

// Read records how far the caller reads into the stream.
func (r *observedReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.bytesRead += n
	return n, err
}

// Close records release of the reader and reports its configured error.
func (r *observedReader) Close() error {
	r.closed = true
	return r.closeErr
}

// TestGetWithLimit verifies exact and empty limits and that overflow consumes only one extra byte.
func TestGetWithLimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		input   string
		limit   int64
		want    string
		wantErr error
		read    int
	}{
		{name: "below", input: "abc", limit: 4, want: "abc", read: 3},
		{name: "exact", input: "abc", limit: 3, want: "abc", read: 3},
		{name: "overflow", input: "abcdefgh", limit: 3, wantErr: ErrTooLarge, read: 4},
		{name: "empty", limit: 0},
		{name: "nonempty at zero", input: "ab", wantErr: ErrTooLarge, read: 1},
		{name: "max limit", input: "abc", limit: math.MaxInt64, want: "abc", read: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &observedReader{Reader: strings.NewReader(tc.input)}
			disk := streamDisk{open: func(ctx context.Context, name string) (io.ReadCloser, error) {
				if ctx == nil || name != "report.txt" {
					t.Fatalf("unexpected stream request for %q with %v", name, ctx)
				}
				return reader, nil
			}}
			data, err := GetWithLimit(nil, disk, "report.txt", tc.limit)
			if !errors.Is(err, tc.wantErr) || string(data) != tc.want {
				t.Fatalf("GetWithLimit = %q, %v, want %q, %v", data, err, tc.want, tc.wantErr)
			}
			if !reader.closed || reader.bytesRead != tc.read {
				t.Fatalf("reader closed = %t, bytes read = %d, want true, %d", reader.closed, reader.bytesRead, tc.read)
			}
		})
	}
}

// TestGetWithLimitReadAndCloseErrors verifies that a partial result is discarded on failure.
func TestGetWithLimitReadAndCloseErrors(t *testing.T) {
	readErr := errors.New("read failed")
	closeErr := errors.New("close failed")
	for _, limit := range []int64{2, 4} {
		reader := &observedReader{
			Reader:   io.MultiReader(strings.NewReader("ab"), iotest.ErrReader(readErr)),
			closeErr: closeErr,
		}
		disk := streamDisk{open: func(context.Context, string) (io.ReadCloser, error) { return reader, nil }}
		got, err := GetWithLimit(context.Background(), disk, "report.txt", limit)
		if got != nil || !errors.Is(err, readErr) || !errors.Is(err, closeErr) || !reader.closed {
			t.Fatalf("GetWithLimit = %q, %v, reader closed = %t", got, err, reader.closed)
		}
	}
}

// TestStreamingValidation verifies rejection before any buffered operation can run.
func TestStreamingValidation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadStream(ctx, stubFS{}, "report.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ReadStream: %v", err)
	}
	if err := WriteStream(ctx, stubFS{}, "report.txt", strings.NewReader("abc")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled WriteStream: %v", err)
	}
	if _, err := GetWithLimit(context.Background(), stubFS{}, "report.txt", -1); !errors.Is(err, ErrForbidden) {
		t.Fatalf("negative byte limit: %v", err)
	}
	if _, err := GetWithLimit(context.Background(), stubFS{}, "report.txt", 4); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported bounded read: %v", err)
	}
	if err := WriteStream(context.Background(), stubFS{}, "report.txt", strings.NewReader("abc")); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported stream write: %v", err)
	}
}

type cancelRead struct {
	cancel context.CancelFunc
}

// Read cancels the request while producing another byte.
func (r cancelRead) Read(p []byte) (int, error) {
	r.cancel()
	return copy(p, "x"), io.EOF
}

// TestGetWithLimitCancellation closes the reader when cancellation occurs during a transfer.
func TestGetWithLimitCancellation(t *testing.T) {
	for _, limit := range []int64{0, 10} {
		ctx, cancel := context.WithCancel(t.Context())
		reader := &observedReader{Reader: cancelRead{cancel: cancel}}
		disk := streamDisk{open: func(context.Context, string) (io.ReadCloser, error) { return reader, nil }}
		got, err := GetWithLimit(ctx, disk, "report.txt", limit)
		cancel()
		if got != nil || !errors.Is(err, context.Canceled) || !reader.closed {
			t.Fatalf("GetWithLimit (limit %d) = %q, %v, reader closed = %t", limit, got, err, reader.closed)
		}
	}
}
