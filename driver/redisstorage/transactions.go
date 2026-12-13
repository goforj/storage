package redisstorage

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/gomodule/redigo/redis"
	"goforj.dev/storage/storagecore"
)

// deleteObjectContext makes source validation and index removal one optimistic transaction.
func (d *driver) deleteObjectContext(ctx context.Context, key string) error {
	return d.deleteObjectRevision(ctx, key, "")
}

// deleteObjectRevision optionally validates the copied revision within the source WATCH.
func (d *driver) deleteObjectRevision(ctx context.Context, key, revision string) error {
	return d.watchTransaction(ctx, []string{d.objectKey(key)}, func(tx *session) error {
		exists, err := redis.Bool(tx.do(ctx, "HEXISTS", d.objectKey(key), "data"))
		if err != nil {
			return err
		}
		if !exists {
			if revision != "" {
				return storagecore.ErrNotFound
			}
			return errDeleteRedispatch
		}
		if revision != "" {
			_, current, err := d.moveFileRevision(ctx, tx, key)
			if err != nil {
				return err
			}
			if current != revision {
				return storagecore.ErrConflict
			}
		}
		err = tx.commit(ctx, func(pipe *batch) error {
			d.queueUnindexDelete(ctx, pipe, key)
			d.queuePruneEmptyDirs(ctx, pipe, objectDirs(key))
			return nil
		})
		return err
	})
}

// deleteDirectoryContext commits only while the directory remains empty across Redis clients.
func (d *driver) deleteDirectoryContext(ctx context.Context, key string) error {
	watchKeys := []string{
		d.objectKey(key),
		d.dirObjectsKey(key),
		d.dirChildrenKey(key),
		d.versionedDirObjectsKey(key),
		d.versionedDirChildrenKey(key),
	}
	return d.watchTransaction(ctx, watchKeys, func(tx *session) error {
		isObject, err := redis.Bool(tx.do(ctx, "HEXISTS", d.objectKey(key), "data"))
		if err != nil {
			return err
		}
		if isObject {
			return errDeleteRedispatch
		}
		exists, hasContents, err := d.directoryStateInTransaction(ctx, tx, key)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("%w: object not found", storagecore.ErrNotFound)
		}
		if hasContents {
			return fmt.Errorf("%w: directory not empty", storagecore.ErrForbidden)
		}
		err = tx.commit(ctx, func(pipe *batch) error {
			pipe.queue("DEL", d.dirObjectsKey(key))
			pipe.queue("DEL", d.dirChildrenKey(key))
			pipe.queue("DEL", d.versionedDirObjectsKey(key))
			pipe.queue("DEL", d.versionedDirChildrenKey(key))
			pipe.queue("SREM", d.versionedDirChildrenKey(parentDir(key)), encodeDirChild(key))
			pipe.queue("SREM", d.dirChildrenKey(parentDir(key)), encodeDirChild(key))
			markers := []any{dirMarkerMember(key), legacyDirMarkerMember(key)}
			pipe.queue("SREM", d.versionedDirObjectsKey(""), markers[0], markers[1])
			for _, dir := range objectDirs(key) {
				pipe.queue("SREM", d.versionedDirObjectsKey(dir), markers[0], markers[1])
			}
			d.queuePruneEmptyDirs(ctx, pipe, objectDirs(key))
			return nil
		})
		return err
	})
}

// ensureObjectPath rejects file-directory collisions before metadata is
// changed, matching filesystems where a path cannot represent both kinds.
func (d *driver) ensureObjectPath(ctx context.Context, tx *session, key string) error {
	directory, _, err := d.directoryStateInTransaction(ctx, tx, key)
	if err != nil {
		return err
	}
	if directory {
		return fmt.Errorf("%w: destination is a directory", storagecore.ErrForbidden)
	}
	for _, parent := range objectDirs(key) {
		exists, err := redis.Bool(tx.do(ctx, "HEXISTS", d.objectKey(parent), "data"))
		if err != nil {
			return fmt.Errorf("storage: redis stat: %w", err)
		}
		if exists {
			return fmt.Errorf("%w: parent path %q is an object", storagecore.ErrForbidden, d.stripPrefix(parent))
		}
	}
	return nil
}

// ensureDirectoryPath rejects directories that would overlap an object while
// retaining idempotent MakeDir behavior for existing directories.
func (d *driver) ensureDirectoryPath(ctx context.Context, client *session, key string) error {
	for _, candidate := range append(objectDirs(key), key) {
		exists, err := redis.Bool(client.do(ctx, "HEXISTS", d.objectKey(candidate), "data"))
		if err != nil {
			return fmt.Errorf("storage: redis stat: %w", err)
		}
		if exists {
			return fmt.Errorf("%w: path %q is an object", storagecore.ErrForbidden, d.stripPrefix(candidate))
		}
	}
	return nil
}

// objectCollisionKeys contains every key whose change can turn an object path
// into a file-directory collision while a WATCH transaction is in flight.
func (d *driver) objectCollisionKeys(key string) []string {
	keys := []string{d.objectKey(key), d.dirObjectsKey(key), d.versionedDirObjectsKey(key)}
	for _, parent := range objectDirs(key) {
		keys = append(keys, d.objectKey(parent))
	}
	return keys
}

// directoryCollisionKeys contains object hashes that must remain absent while
// MakeDir records its directory indexes.
func (d *driver) directoryCollisionKeys(key string) []string {
	candidates := append(objectDirs(key), key)
	keys := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		keys = append(keys, d.objectKey(candidate))
	}
	return keys
}

// watchTransaction retries optimistic transactions until they commit or the
// caller's context ends, making collision checks atomic across Redis clients.
func (d *driver) watchTransaction(ctx context.Context, keys []string, fn func(*session) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := d.client.watch(ctx, fn, keys...)
		if errors.Is(err, errWatchConflict) {
			continue
		}
		return err
	}
}

// DeleteMoveDirectory prevents move cleanup from redispatching to a newly created file.
func (d *driver) DeleteMoveDirectory(ctx context.Context, name string) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	key, err := d.key(name)
	if err != nil {
		return err
	}
	if d.stripPrefix(key) == "" {
		return fmt.Errorf("%w: logical root cannot be deleted", storagecore.ErrForbidden)
	}
	err = d.deleteDirectoryContext(ctx, key)
	if errors.Is(err, errDeleteRedispatch) {
		return storagecore.ErrConflict
	}
	return err
}

// CopyMoveFile records the source revision together with its payload before writing the destination.
func (d *driver) CopyMoveFile(ctx context.Context, src, dst string) (string, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	key, err := d.key(src)
	if err != nil {
		return "", err
	}
	if d.stripPrefix(key) == "" {
		return "", fmt.Errorf("%w: logical root cannot be copied", storagecore.ErrForbidden)
	}
	data, revision, err := d.moveFileRevision(ctx, d.client, key)
	if err != nil {
		return "", err
	}
	if err := d.Put(ctx, dst, []byte(data)); err != nil {
		return "", err
	}
	return revision, nil
}

// DeleteMoveFile uses the existing WATCH transaction to preserve a concurrently rewritten source.
func (d *driver) DeleteMoveFile(ctx context.Context, src, revision string) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := d.key(src)
	if err != nil {
		return err
	}
	if d.stripPrefix(key) == "" || revision == "" {
		return fmt.Errorf("%w: conditional deletion requires an object path and revision", storagecore.ErrForbidden)
	}
	return d.deleteObjectRevision(ctx, key, revision)
}

// moveFileRevision uses the existing hash layout, including legacy objects that lack a modification timestamp.
func (d *driver) moveFileRevision(ctx context.Context, client *session, key string) (string, string, error) {
	fields, err := redis.Values(client.do(ctx, "HMGET", d.objectKey(key), "data", "modtime"))
	if err != nil {
		return "", "", err
	}
	data, ok := fields[0].([]byte)
	if !ok {
		return "", "", storagecore.ErrNotFound
	}
	modified, _ := fields[1].([]byte)
	return string(data), fmt.Sprintf("%x:%s", sha256.Sum256([]byte(data)), modified), nil
}
