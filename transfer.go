package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/goforj/storage/storagecore"
)

// CopyFile streams one logical file between two disks and closes the source reader.
// A successful copy replaces the destination if it exists. The source is left intact.
// Compatible S3 disks can copy without streaming bytes through the application.
// Otherwise, both disks must support the corresponding streaming operation.
// @group GoDoc
func CopyFile(ctx context.Context, src Storage, srcPath string, dst Storage, dstPath string) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if copier, ok := dst.(interface {
		CopyFileFrom(context.Context, storagecore.Storage, string, string) (bool, error)
	}); ok {
		if copied, err := copier.CopyFileFrom(ctx, src, srcPath, dstPath); copied || err != nil {
			return err
		}
	}
	writer, ok := dst.(streamWriter)
	if !ok {
		return fmt.Errorf("storage: copy destination: %w", ErrUnsupported)
	}
	reader, err := ReadStream(ctx, src, srcPath)
	if err != nil {
		return fmt.Errorf("storage: open copy source: %w", err)
	}
	if err := writer.WriteStream(ctx, dstPath, reader); err != nil {
		return fmt.Errorf("storage: write copy destination: %w", errors.Join(err, reader.Close()))
	}
	if err := reader.Close(); err != nil {
		return fmt.Errorf("storage: close copy source after writing destination: %w", err)
	}
	return nil
}
