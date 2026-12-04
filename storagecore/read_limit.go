package storagecore

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// ErrTooLarge reports that a file exceeds the requested byte limit.
var ErrTooLarge = errors.New("storage: file exceeds byte limit")

// ReadWithLimit reads up to limit bytes and returns ErrTooLarge if another byte is available.
func ReadWithLimit(ctx context.Context, stream io.Reader, limit int64) ([]byte, error) {
	if limit < 0 {
		return nil, fmt.Errorf("%w: byte limit must be non-negative", ErrForbidden)
	}
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
