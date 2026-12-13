package redisstorage

import (
	"context"
	"errors"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/gomodule/redigo/redis"
)

// interruptedConn models failures before MULTI, during a batch, or while receiving EXEC.
type interruptedConn struct {
	redis.ConnWithContext
	fail  string
	reply []any
}

var errInterrupted = errors.New("interrupted connection")

// Send injects a buffered-write failure before any response is available.
func (c interruptedConn) Send(cmd string, _ ...any) error {
	if c.fail == cmd {
		return errInterrupted
	}
	return nil
}

// DoContext distinguishes transport failure from a Redis null EXEC reply.
func (c interruptedConn) DoContext(_ context.Context, cmd string, _ ...any) (any, error) {
	if cmd == c.fail {
		return nil, errInterrupted
	}
	return c.reply, nil
}

// TestInterruptedBatch ensures ambiguous and malformed replies never trigger transaction replay.
func TestInterruptedBatch(t *testing.T) {
	ctx := t.Context()
	for _, cmd := range []string{"MULTI", "SET", "EXEC"} {
		s := &session{pinned: interruptedConn{fail: cmd}}
		err := s.commit(ctx, func(b *batch) error { b.queue("SET", "key", "value"); return nil })
		if !errors.Is(err, errInterrupted) {
			t.Fatalf("%s failure = %v", cmd, err)
		}
	}
	for _, reply := range [][]any{{}, {int64(42)}} {
		b := &batch{session: &session{pinned: interruptedConn{fail: "unused", reply: reply}}}
		b.members("members")
		if err := b.exec(ctx); err == nil || errors.Is(err, errWatchConflict) {
			t.Fatalf("invalid reply %v yielded %v", reply, err)
		}
	}
}

// TestAbortBeforeExec checks cancellation and failed transaction setup without writing a mutation.
func TestAbortBeforeExec(t *testing.T) {
	ctx := t.Context()
	d := newMiniRedisDriver(t, "")
	if err := d.client.watch(ctx, func(tx *session) error {
		return tx.commit(ctx, func(b *batch) error { b.queue("SET", "key", "value"); return errInterrupted })
	}); !errors.Is(err, errInterrupted) {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := (&batch{session: d.client}).exec(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := redis.String(d.client.do(ctx, "GET", "key")); !errors.Is(err, redis.ErrNil) {
		t.Fatalf("aborted mutation visible: %v", err)
	}
	bad := &session{Pool: &redis.Pool{Dial: func() (redis.Conn, error) { return nil, errInterrupted }}}
	defer bad.Close()
	if err := bad.watch(ctx, func(*session) error { return nil }, "key"); !errors.Is(err, errInterrupted) {
		t.Fatal(err)
	}
}

// TestWatchRejected prevents unguarded writes when Redis refuses transaction setup.
func TestWatchRejected(t *testing.T) {
	server := miniredis.RunT(t)
	d := newMiniRedisDriverForServer(t, server, "")
	server.SetError("ERR watch unavailable")
	err := d.client.watch(t.Context(), func(*session) error {
		t.Fatal("ran transaction after rejected WATCH")
		return nil
	}, "key")
	if err == nil || errors.Is(err, errWatchConflict) {
		t.Fatalf("watch error = %v", err)
	}
}

// TestRejectedMulti ensures a refused transaction cannot turn queued writes into ordinary commands.
func TestRejectedMulti(t *testing.T) {
	srv := miniredis.RunT(t)
	d := newMiniRedisDriverForServer(t, srv, "")
	srv.Server().SetPreHook(func(c *server.Peer, cmd string, _ ...string) bool {
		if cmd != "MULTI" {
			return false
		}
		c.WriteError("ERR MULTI disabled")
		return true
	})
	err := d.client.commit(t.Context(), func(b *batch) error {
		b.queue("SET", "unguarded", "value")
		return nil
	})
	if err == nil || srv.Exists("unguarded") {
		t.Fatalf("rejected MULTI returned %v, mutation visible = %v", err, srv.Exists("unguarded"))
	}
}
