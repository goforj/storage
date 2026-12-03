package azureblobstorage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"sync"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/goforj/storage/storagecore"
)

const (
	streamBlockSize  = 4 << 20
	stageConcurrency = 2
)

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
	_, err = uploadBlocks(ctx, d.container.NewBlockBlobClient(key), reader, streamBlockSize, nil, nil)
	return err
}

// uploadBlocks publishes the blob after EOF and all in-flight blocks have succeeded.
func uploadBlocks(ctx context.Context, client *blockblob.Client, src io.Reader, blockSize int64, metadata map[string]*string, headers *blob.HTTPHeaders) (blockblob.CommitBlockListResponse, error) {
	stageCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var stages sync.WaitGroup
	buffers := make(chan []byte, stageConcurrency)
	for range stageConcurrency {
		buffers <- nil
	}

	var blockIDs []string
	// Match the SDK block ID length when a blob has blocks from an earlier upload.
	var blockID [64]byte
	rand.Read(blockID[:16])

readBlocks:
	for {
		var block []byte
		select {
		case <-stageCtx.Done():
			break readBlocks
		case block = <-buffers:
		}
		if block == nil {
			block = make([]byte, blockSize)
		}
		n, readErr := readUploadBlock(stageCtx, src, block)
		if readErr != nil && readErr != io.EOF {
			stop(readErr)
			break
		}
		if readErr == io.EOF && len(blockIDs) == 0 {
			result, err := client.Upload(ctx, newBlockBody(block[:n]), &blockblob.UploadOptions{Metadata: metadata, HTTPHeaders: headers})
			return blockblob.CommitBlockListResponse{
				ETag: result.ETag, VersionID: result.VersionID, LastModified: result.LastModified,
			}, wrapError(err)
		}
		if n > 0 {
			binary.BigEndian.PutUint32(blockID[16:], uint32(len(blockIDs)))
			id := base64.StdEncoding.EncodeToString(blockID[:])
			blockIDs = append(blockIDs, id)
			stages.Go(func() {
				body := newBlockBody(block[:n])
				_, err := client.StageBlock(stageCtx, id, body, nil)
				if err != nil {
					stop(err)
				}
				body.Close()
				buffers <- block
			})
		}
		if readErr == io.EOF {
			break
		}
	}
	stages.Wait()
	if err := context.Cause(stageCtx); err != nil {
		return blockblob.CommitBlockListResponse{}, wrapError(err)
	}
	result, err := client.CommitBlockList(ctx, blockIDs, &blockblob.CommitBlockListOptions{Metadata: metadata, HTTPHeaders: headers})
	return result, wrapError(err)
}

// blockBody detaches the buffer on close before the upload reuses it. The HTTP
// transport may still hold a reference to the body after StageBlock returns.
type blockBody struct {
	mu     sync.Mutex
	reader bytes.Reader
}

// newBlockBody gives one request exclusive access to its block until close.
func newBlockBody(block []byte) *blockBody {
	body := &blockBody{}
	body.reader.Reset(block)
	return body
}

// Read serializes body reads with retries and buffer release.
func (b *blockBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reader.Read(p)
}

// Seek lets the SDK rewind the same block for a retry.
func (b *blockBody) Seek(offset int64, whence int) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reader.Seek(offset, whence)
}

// Close detaches the buffer so a late transport read cannot access reused data.
func (b *blockBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reader.Reset(nil)
	return nil
}

// readUploadBlock preserves source errors that arrive with the last bytes of a block.
func readUploadBlock(ctx context.Context, src io.Reader, block []byte) (int, error) {
	read := 0
	emptyReads := 0
	for read < len(block) {
		if err := ctx.Err(); err != nil {
			return read, err
		}
		n, err := src.Read(block[read:])
		read += n
		if canceled := ctx.Err(); canceled != nil {
			return read, canceled
		}
		if err != nil {
			return read, err
		}
		if n == 0 {
			emptyReads++
			if emptyReads == 100 {
				return read, io.ErrNoProgress
			}
		} else {
			emptyReads = 0
		}
	}
	return read, nil
}

type boundedUploadReader struct {
	ctx    context.Context
	reader io.LimitedReader
}

// Read probes past the last permitted byte before allowing the upload to commit.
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
	return n, err
}
