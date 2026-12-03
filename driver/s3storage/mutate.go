package s3storage

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/goforj/storage/storagecore"
)

// DeleteEntry deletes the selected file or empty directory. A missing entry of that kind is already deleted.
func (d *driver) DeleteEntry(ctx context.Context, entry storagecore.Entry) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if entry.IsDir {
		return d.deleteDirectoryMarker(ctx, entry.Path, true)
	}
	key, err := d.fileKey(entry.Path)
	if err != nil {
		return err
	}
	return d.deleteFileKey(ctx, key)
}

// deleteFileKey removes exactly the named object key without resolving directory markers.
func (d *driver) deleteFileKey(ctx context.Context, key string) error {
	_, err := d.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(d.bucket), Key: aws.String(key)})
	return wrapError(err)
}

// MoveEntry moves a file or directory without acting on the other kind at the source path.
func (d *driver) MoveEntry(ctx context.Context, entry storagecore.Entry, dst string) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	source, err := storagecore.NormalizePath(entry.Path)
	if err != nil {
		return err
	}
	target, err := storagecore.NormalizePath(dst)
	if err != nil {
		return err
	}
	if source == "" || target == "" {
		return fmt.Errorf("%w: move requires non-root paths", storagecore.ErrForbidden)
	}
	if entry.IsDir {
		move := &explicitDirectoryMove{driver: d, source: source}
		return storagecore.MoveDir(ctx, move, source, target)
	}
	revision, err := d.CopyMoveFile(ctx, source, target)
	if err != nil || source == target {
		return err
	}
	return d.DeleteMoveFile(ctx, source, revision)
}

type explicitDirectoryMove struct {
	*driver
	source string
}

// Stat checks the source prefix directly. Destination checks still consider either entry kind.
func (m *explicitDirectoryMove) Stat(ctx context.Context, p string) (storagecore.Entry, error) {
	if p != m.source {
		return m.driver.Stat(ctx, p)
	}
	key, err := m.fileKey(p)
	if err != nil {
		return storagecore.Entry{}, err
	}
	page, err := m.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket: aws.String(m.bucket), Prefix: aws.String(key + "/"), MaxKeys: aws.Int32(1),
	})
	if err != nil {
		return storagecore.Entry{}, wrapError(err)
	}
	if len(page.Contents) == 0 {
		return storagecore.Entry{}, fmt.Errorf("%w: S3 directory %q", storagecore.ErrNotFound, p)
	}
	return storagecore.Entry{Path: p, IsDir: true}, nil
}

// Walk lists the directory prefix even when a same-name file exists at its root.
func (m *explicitDirectoryMove) Walk(ctx context.Context, p string, fn func(storagecore.Entry) error) error {
	key, err := m.fileKey(p)
	if err != nil {
		return err
	}
	return m.walkDirectory(ctx, p, key+"/", true, fn)
}

// DeleteMoveDirectory uses conditional marker deletion during explicit moves.
func (m *explicitDirectoryMove) DeleteMoveDirectory(ctx context.Context, p string) error {
	return m.deleteDirectoryMarker(ctx, p, true)
}

// DeleteMoveDestination rolls back only the destination kind created by this move.
func (m *explicitDirectoryMove) DeleteMoveDestination(ctx context.Context, entry storagecore.Entry) error {
	return m.DeleteEntry(ctx, entry)
}
