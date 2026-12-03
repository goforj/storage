package azureblobstorage

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/goforj/storage/storagecore"
)

const streamBlockSize = 4 << 20

// WriteStream stages blocks from a reader and commits them only after EOF.
func (d *driver) WriteStream(ctx context.Context, p string, src io.Reader) error {
	ctx = normalizeContext(ctx)
	_, key, err := d.logical(ctx, p, false)
	if err != nil {
		return err
	}
	if src == nil {
		return fmt.Errorf("%w: an Azure Blob upload reader is required", storagecore.ErrForbidden)
	}
	reader := &boundedUploadReader{
		ctx: ctx, reader: io.LimitedReader{R: src, N: streamBlockSize * int64(blockblob.MaxBlocks)},
	}
	_, err = d.container.NewBlockBlobClient(key).UploadStream(ctx, reader, &blockblob.UploadStreamOptions{
		BlockSize: streamBlockSize, Concurrency: 2,
	})
	return wrapError(err)
}

type boundedUploadReader struct {
	ctx        context.Context
	reader     io.LimitedReader
	emptyReads int
}

// Read probes past the last permitted byte and surfaces source failures before the SDK can commit.
func (r *boundedUploadReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	var n int
	var err error
	if r.reader.N == 0 {
		var extra [1]byte
		n, err = r.reader.R.Read(extra[:])
		if n != 0 {
			return 0, fmt.Errorf("%w: Azure Blob stream exceeds %d bytes", storagecore.ErrForbidden, streamBlockSize*int64(blockblob.MaxBlocks))
		}
	} else {
		n, err = r.reader.Read(p)
	}
	if canceled := r.ctx.Err(); canceled != nil {
		return 0, canceled
	}
	if err != nil && !errors.Is(err, io.EOF) {
		// The SDK discards a read error when the returned bytes fill a block.
		return 0, err
	}
	if n == 0 && err == nil {
		r.emptyReads++
		if r.emptyReads == 100 {
			return 0, io.ErrNoProgress
		}
	} else {
		r.emptyReads = 0
	}
	return n, err
}
