package azureblobstorage

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/goforj/storage/storagecore"
)

type fullErrorReader struct{ err error }

// Read reports a source failure alongside the final bytes of a block.
func (r fullErrorReader) Read(p []byte) (int, error) {
	return len(p), r.err
}

type stuckUploadReader struct{}

// Read produces no data and never signals EOF.
func (stuckUploadReader) Read([]byte) (int, error) { return 0, nil }

// TestBoundedUploadReader validates the final byte, non-EOF errors, and cancellation.
func TestBoundedUploadReader(t *testing.T) {
	failed := errors.New("source failed")
	for _, tc := range []struct {
		name    string
		reader  io.Reader
		limit   int64
		want    string
		wantErr error
	}{
		{"empty", strings.NewReader(""), 0, "", nil},
		{"exact", strings.NewReader("data"), 4, "data", nil},
		{"shorter", strings.NewReader("data"), 5, "data", nil},
		{"excess", strings.NewReader("extra"), 4, "extr", storagecore.ErrForbidden},
		{"source error at boundary", fullErrorReader{failed}, 4, "", failed},
		{"no progress", stuckUploadReader{}, 4, "", io.ErrNoProgress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &boundedUploadReader{ctx: t.Context(), reader: io.LimitedReader{R: tc.reader, N: tc.limit}}
			got, err := io.ReadAll(reader)
			if string(got) != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf("read = %q, %v", got, err)
			}
		})
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (&boundedUploadReader{ctx: canceled}).Read(make([]byte, 4)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}

	exact := &exactReader{ctx: t.Context(), reader: io.LimitedReader{R: fullErrorReader{failed}, N: 4}}
	if n, err := exact.Read(make([]byte, 4)); n != 0 || !errors.Is(err, failed) {
		t.Fatalf("sized reader returned %d bytes with %v", n, err)
	}
}

// TestWriteStreamValidation rejects invalid input before contacting Azure.
func TestWriteStreamValidation(t *testing.T) {
	d := &driver{}
	if err := d.WriteStream(t.Context(), "file", nil); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("nil reader: %v", err)
	}
	if err := d.WriteStream(t.Context(), "", strings.NewReader("file")); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("root path: %v", err)
	}
}

type cancelOnRead struct{ cancel context.CancelFunc }

// Read cancels an active upload as soon as its source is read.
func (r cancelOnRead) Read(p []byte) (int, error) {
	r.cancel()
	return copy(p, "x"), nil
}

// TestBoundedUploadReaderCancellation checks that a concurrent cancel discards newly read bytes.
func TestBoundedUploadReaderCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader := &boundedUploadReader{ctx: ctx, reader: io.LimitedReader{R: cancelOnRead{cancel}, N: 1}}
	if n, err := reader.Read(nil); n != 0 || err != nil {
		t.Fatalf("empty read = %d, %v", n, err)
	}
	if n, err := reader.Read(make([]byte, 1)); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read = %d, %v", n, err)
	}
}
