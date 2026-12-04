package storagecore

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// TestRemoteReadWithoutStream checks validation and unsupported custom adapters.
func TestRemoteReadWithoutStream(t *testing.T) {
	disk := NewRemotePathStorage(nil, false)
	if _, err := disk.ReadStream(t.Context(), "../path"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("invalid path error = %v", err)
	}
	if _, err := disk.ReadStream(t.Context(), "file"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported stream error = %v", err)
	}
}

// TestReadWithLimitRejectsInvalidArguments verifies validation runs before reading.
func TestReadWithLimitRejectsInvalidArguments(t *testing.T) {
	reader := strings.NewReader("original")
	if _, err := ReadWithLimit(t.Context(), reader, -1); !errors.Is(err, ErrForbidden) {
		t.Fatalf("negative limit error = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadWithLimit(ctx, reader, 8); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read error = %v", err)
	}
	if got, err := io.ReadAll(reader); err != nil || string(got) != "original" {
		t.Fatalf("reader = %q, %v", got, err)
	}
}

// TestReadWithLimitPreservesReadErrors checks both the main read and the EOF probe.
func TestReadWithLimitPreservesReadErrors(t *testing.T) {
	failed := errors.New("transfer failed")
	for _, prefix := range []string{"", "abc"} {
		reader := io.MultiReader(strings.NewReader(prefix), iotest.ErrReader(failed))
		if got, err := ReadWithLimit(t.Context(), reader, 3); got != nil || !errors.Is(err, failed) {
			t.Fatalf("read after %q = %q, %v", prefix, got, err)
		}
	}
}

type limitCancelReader struct {
	cancel context.CancelFunc
}

// Read cancels the context at the point the source returns data.
func (r limitCancelReader) Read(p []byte) (int, error) {
	r.cancel()
	return copy(p, "x"), io.EOF
}

// TestReadWithLimitChecksCancellationAfterIO checks both the buffered read and the EOF probe.
func TestReadWithLimitChecksCancellationAfterIO(t *testing.T) {
	for _, limit := range []int64{8, 0} {
		ctx, cancel := context.WithCancel(t.Context())
		got, err := ReadWithLimit(ctx, limitCancelReader{cancel}, limit)
		cancel()
		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("read with limit %d = %q, %v", limit, got, err)
		}
	}
}
