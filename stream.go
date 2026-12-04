package storage

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/goforj/storage/storagecore"
)

// ErrTooLarge reports that a file exceeds the requested byte limit.
var ErrTooLarge = storagecore.ErrTooLarge

// ReadStream opens a logical file for incremental reads. Close the returned reader
// when done. The context applies until the reader is closed.
// Drivers without streaming reads return ErrUnsupported.
// @group GoDoc
func ReadStream(ctx context.Context, disk Storage, path string) (io.ReadCloser, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stream, ok := disk.(interface {
		ReadStream(context.Context, string) (io.ReadCloser, error)
	})
	if !ok {
		return nil, ErrUnsupported
	}
	return stream.ReadStream(ctx, path)
}

// streamWriter is the optional capability shared by uploads and cross-disk copies.
type streamWriter interface {
	WriteStream(context.Context, string, io.Reader) error
}

// WriteStream stores the contents of src at a logical path. The caller owns src.
// Drivers without streaming writes return ErrUnsupported.
// @group GoDoc
func WriteStream(ctx context.Context, disk Storage, path string, src io.Reader) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	stream, ok := disk.(streamWriter)
	if !ok {
		return ErrUnsupported
	}
	return stream.WriteStream(ctx, path, src)
}

// GetWithLimit reads a file into memory with a caller-supplied byte limit. It returns `ErrTooLarge` and no data if the file exceeds the limit. A zero limit accepts only an empty file. All first-class drivers support bounded reads. A custom driver must support streamed or bounded reads.
//
// Use a limit your application can afford to hold in memory. Use `storage.ReadStream` to process larger files on drivers that expose a stream.
//
// See the [local streaming example](examples/local_stream/main.go) for a write and read.
// @group Streaming
func GetWithLimit(ctx context.Context, disk Storage, path string, limit int64) ([]byte, error) {
	if limit < 0 {
		return nil, fmt.Errorf("%w: byte limit must be non-negative", ErrForbidden)
	}
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if bounded, ok := disk.(interface {
		GetWithLimit(context.Context, string, int64) ([]byte, error)
	}); ok {
		return bounded.GetWithLimit(ctx, path, limit)
	}
	stream, err := ReadStream(ctx, disk, path)
	if err != nil {
		return nil, err
	}
	data, readErr := storagecore.ReadWithLimit(ctx, stream, limit)
	if err := errors.Join(readErr, stream.Close()); err != nil {
		return nil, err
	}
	return data, nil
}
