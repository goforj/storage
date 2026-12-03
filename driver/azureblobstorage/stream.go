package azureblobstorage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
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
	client := d.container.NewBlockBlobClient(key)
	var blockIDs []string
	// Match the SDK block ID length when a blob has blocks from an earlier upload.
	var blockID [64]byte
	rand.Read(blockID[:16])
	for {
		// Keep each request's buffer alive and separate from subsequent reads.
		block := make([]byte, streamBlockSize)
		n, readErr := readUploadBlock(reader, block)
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		body := streaming.NopCloser(bytes.NewReader(block[:n]))
		if readErr == io.EOF && len(blockIDs) == 0 {
			_, err := client.Upload(ctx, body, nil)
			return wrapError(err)
		}
		if n > 0 {
			binary.BigEndian.PutUint32(blockID[16:], uint32(len(blockIDs)))
			id := base64.StdEncoding.EncodeToString(blockID[:])
			if _, err := client.StageBlock(ctx, id, body, nil); err != nil {
				return wrapError(err)
			}
			blockIDs = append(blockIDs, id)
		}
		if readErr == io.EOF {
			_, err := client.CommitBlockList(ctx, blockIDs, nil)
			return wrapError(err)
		}
	}
}

// readUploadBlock preserves source errors that arrive with the last bytes of a block.
func readUploadBlock(src io.Reader, block []byte) (int, error) {
	read := 0
	for read < len(block) {
		n, err := src.Read(block[read:])
		read += n
		if err != nil {
			return read, err
		}
	}
	return read, nil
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
	if err != nil && err != io.EOF {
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
