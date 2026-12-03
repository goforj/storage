package storage

import (
	"context"

	"github.com/goforj/storage/storagecore"
)

// EntryMutator changes entries on disks that can address files and directories separately.
// @group GoDoc
type EntryMutator = storagecore.EntryMutator

// DeleteEntry removes the file or empty directory selected by entry. Disks without entry mutations return ErrUnsupported.
// @group GoDoc
func DeleteEntry(ctx context.Context, disk Storage, entry Entry) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	mutator, ok := disk.(EntryMutator)
	if !ok {
		return ErrUnsupported
	}
	return mutator.DeleteEntry(ctx, entry)
}

// MoveEntry moves the file or directory selected by entry to dst on the same disk. Disks without entry mutations return ErrUnsupported.
// @group GoDoc
func MoveEntry(ctx context.Context, disk Storage, entry Entry, dst string) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	mutator, ok := disk.(EntryMutator)
	if !ok {
		return ErrUnsupported
	}
	return mutator.MoveEntry(ctx, entry, dst)
}
