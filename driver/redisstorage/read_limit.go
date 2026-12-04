package redisstorage

import (
	"context"
	"errors"
	"fmt"

	"github.com/goforj/storage/storagecore"
	"github.com/redis/go-redis/v9"
)

const boundedGetScript = `
if redis.call("HSTRLEN", KEYS[1], "data") > tonumber(ARGV[1]) then
	return -1
end
return redis.call("HGET", KEYS[1], "data")
`

// GetWithLimit checks and retrieves the hash field in one Redis operation.
func (d *driver) GetWithLimit(ctx context.Context, p string, limit int64) ([]byte, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 0 {
		return nil, fmt.Errorf("%w: byte limit must be non-negative", storagecore.ErrForbidden)
	}
	key, err := d.key(p)
	if err != nil {
		return nil, err
	}
	if d.stripPrefix(key) == "" {
		return nil, fmt.Errorf("%w: logical root cannot be read as an object", storagecore.ErrForbidden)
	}
	result, err := d.client.Eval(ctx, boundedGetScript, []string{d.objectKey(key)}, limit).Result()
	if errors.Is(err, redis.Nil) {
		return nil, storagecore.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("storage: redis bounded get: %w", err)
	}
	if data, ok := result.(string); ok {
		return []byte(data), nil
	}
	return nil, storagecore.ErrTooLarge
}
