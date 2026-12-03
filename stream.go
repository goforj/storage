package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// ErrTooLarge reports that a file exceeds the requested byte limit.
var ErrTooLarge = errors.New("storage: file exceeds byte limit")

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

// GetWithLimit reads a file into memory with a caller-supplied byte limit. It returns `ErrTooLarge` and no data if the file exceeds the limit. A zero limit accepts only an empty file. Drivers without streaming reads return `ErrUnsupported`.
//
// Local, S3, GCS, and Azure Blob support bounded reads and `storage.ReadStream`. Local and S3 support `storage.WriteStream`. Both commit the replacement after the stream reaches EOF.
//
// See the [local streaming example](examples/local_stream/main.go) for a write and read.
// @group Streaming
func GetWithLimit(ctx context.Context, disk Storage, path string, limit int64) ([]byte, error) {
	if limit < 0 {
		return nil, fmt.Errorf("%w: byte limit must be non-negative", ErrForbidden)
	}
	ctx = normalizeContext(ctx)
	stream, err := ReadStream(ctx, disk, path)
	if err != nil {
		return nil, err
	}
	data, readErr := readWithLimit(ctx, stream, limit)
	if err := errors.Join(readErr, stream.Close()); err != nil {
		return nil, err
	}
	return data, nil
}

// readWithLimit checks for one extra byte without overflowing at the largest limit.
func readWithLimit(ctx context.Context, stream io.Reader, limit int64) ([]byte, error) {
	reader := io.LimitReader(stream, limit)
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if int64(len(data)) == limit {
		var extra [1]byte
		_, err := io.ReadFull(stream, extra[:])
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		switch {
		case err == nil:
			return nil, fmt.Errorf("%w: limit is %d bytes", ErrTooLarge, limit)
		case err != io.EOF:
			return nil, err
		}
	}
	return data, nil
}
