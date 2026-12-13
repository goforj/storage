package redisstorage

import (
	"context"
	"errors"
	"time"

	"github.com/gomodule/redigo/redis"
	"goforj.dev/storage/storagecore"
)

var errWatchConflict = errors.New("storage: redis watched keys changed")

// session pins reads and index updates to one connection while WATCH is active.
type session struct {
	*redis.Pool
	pinned redis.Conn
}

// newSession authenticates every new connection before using the configured database.
func newSession(cfg storagecore.ResolvedConfig) *session {
	return &session{Pool: &redis.Pool{
		MaxIdle: 16, MaxActive: 64, Wait: true, IdleTimeout: time.Minute,
		DialContext: func(ctx context.Context) (redis.Conn, error) {
			return redis.DialContext(ctx, "tcp", cfg.RedisAddr,
				redis.DialUsername(cfg.RedisUsername),
				redis.DialPassword(cfg.RedisPassword),
				redis.DialDatabase(cfg.RedisDB),
				redis.DialConnectTimeout(5*time.Second),
				redis.DialReadTimeout(3*time.Second),
				redis.DialWriteTimeout(3*time.Second),
				redis.DialKeepAlive(5*time.Minute),
			)
		},
	}}
}

// borrow returns an existing transaction socket or borrows one for a single operation.
func (s *session) borrow(ctx context.Context) (redis.Conn, func(), error) {
	if s.pinned != nil {
		return s.pinned, func() {}, nil
	}
	c, err := s.GetContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	return c, func() { _ = c.Close() }, nil
}

// do avoids retrying writes when the server may already have committed them.
func (s *session) do(ctx context.Context, cmd string, args ...any) (any, error) {
	c, release, err := s.borrow(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return redis.DoContext(c, ctx, cmd, args...)
}

// watch keeps the same connection until EXEC or until the pool clears the watch on Close.
func (s *session) watch(ctx context.Context, fn func(*session) error, keys ...string) error {
	c, err := s.GetContext(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	tx := &session{Pool: s.Pool, pinned: c}
	if err := tx.watchKeys(ctx, keys...); err != nil {
		return err
	}
	return fn(tx)
}

// watchKeys expands the watch set as directory traversal discovers more children.
func (s *session) watchKeys(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	_, err := s.do(ctx, "WATCH", redis.Args{}.AddFlat(keys)...)
	return err
}

type operation struct {
	cmd    string
	args   []any
	decode func(any) error
}
type batch struct {
	session *session
	atomic  bool
	ops     []operation
}

// queue defers command writes until the entire index change is ready.
func (b *batch) queue(cmd string, args ...any) {
	b.ops = append(b.ops, operation{cmd: cmd, args: args})
}

// hash keeps the data and modification fields in one command.
func (b *batch) hash(key string, fields map[string]any) {
	b.queue("HSET", redis.Args{key}.AddFlat(fields)...)
}

// members decodes both index generations after the pipeline completes.
func (b *batch) members(key string) *[]string {
	var result []string
	b.ops = append(b.ops, operation{"SMEMBERS", []any{key}, func(v any) error {
		var err error
		result, err = redis.Strings(v, nil)
		return err
	}})
	return &result
}

// contains checks the directory marker without loading all of its siblings.
func (b *batch) contains(key, member string) *bool {
	var result bool
	b.ops = append(b.ops, operation{"SISMEMBER", []any{key, member}, func(v any) error {
		var err error
		result, err = redis.Bool(v, nil)
		return err
	}})
	return &result
}

// commit publishes the object and all index mutations together.
func (s *session) commit(ctx context.Context, build func(*batch) error) error {
	b := &batch{session: s, atomic: true}
	if err := build(b); err != nil {
		return err
	}
	return b.exec(ctx)
}

// exec checks individual Redis errors even when the surrounding EXEC succeeded.
// Only an explicit null EXEC reply is safe to retry as a WATCH conflict.
func (b *batch) exec(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c, release, err := b.session.borrow(ctx)
	if err != nil {
		return err
	}
	defer release()
	if b.atomic {
		// A rejected MULTI leaves the connection in normal mode. Never pipeline writes ahead of its acknowledgement.
		if _, err := redis.DoContext(c, ctx, "MULTI"); err != nil {
			return err
		}
	}
	for _, op := range b.ops {
		if err := c.Send(op.cmd, op.args...); err != nil {
			return err
		}
	}
	var replies []any
	if b.atomic {
		replies, err = redis.Values(redis.DoContext(c, ctx, "EXEC"))
		if errors.Is(err, redis.ErrNil) {
			return errWatchConflict
		}
	} else {
		replies, err = redis.Values(redis.DoContext(c, ctx, ""))
	}
	if err != nil {
		return err
	}
	if len(replies) != len(b.ops) {
		return errors.New("storage: incomplete Redis batch response")
	}
	for i, reply := range replies {
		if failure, ok := reply.(error); ok {
			return failure
		}
		if decode := b.ops[i].decode; decode != nil {
			if err := decode(reply); err != nil {
				return err
			}
		}
	}
	return nil
}
