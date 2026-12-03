package smbstorage

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"testing"
	"time"

	"github.com/goforj/storage/storagecore"
)

// TestConfiguration validates share and credentials before dialing.
func TestConfiguration(t *testing.T) {
	cfg := Config{Address: "localhost", Share: "backups", User: "storage", Password: "example", Domain: "EXAMPLE", Prefix: "nightly"}
	factory, ok := storagecore.LookupDriver(cfg.DriverName())
	if !ok {
		t.Fatal("smb driver was not registered")
	}
	resolved := cfg.ResolvedConfig()
	if resolved.SMBUser != cfg.User || resolved.SMBPassword != cfg.Password ||
		resolved.SMBDomain != cfg.Domain || resolved.SMBAddress != cfg.Address ||
		resolved.SMBShare != cfg.Share || resolved.Prefix != cfg.Prefix {
		t.Fatal("resolved SMB configuration lost settings")
	}
	for _, cfg := range []Config{
		{Address: "localhost", Share: "backups"},
		{Address: "localhost", Share: `host\share`, User: "storage", Password: "example"},
		{Address: "localhost", Share: "backups", User: "storage", Password: "example", Prefix: "../escape"},
	} {
		if _, err := New(context.Background(), cfg); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("invalid SMB configuration error = %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := factory(ctx, resolved); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled setup = %v", err)
	}
}

// TestAddress covers default and explicit endpoint ports.
func TestAddress(t *testing.T) {
	for input, want := range map[string]string{
		"fileserver": "fileserver:445", "127.0.0.1:1445": "127.0.0.1:1445",
		"::1": "[::1]:445", "[::1]:1445": "[::1]:1445",
	} {
		if got, _, err := smbAddress(input); err != nil || got != want {
			t.Fatalf("smbAddress(%q) = %q, %v", input, got, err)
		}
	}
	for _, input := range []string{"", "fileserver:65536", "fileserver:bad", "/host", "a:b:c", ":445"} {
		if _, _, err := smbAddress(input); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("smbAddress(%q) error = %v", input, err)
		}
	}
}

// TestLogicalPath rejects Windows special names, streams, and traversal.
func TestLogicalPath(t *testing.T) {
	path, err := logicalPath(`notes\normal.txt`, false)
	if err != nil || path != "notes/normal.txt" {
		t.Fatalf("logical path = %q, %v", path, err)
	}
	for _, name := range []string{"../outside", "/", "root/file:stream", "root/CON.txt", "root/LPT9", "root/COM¹", "root/dir./file", "root/dir /file", "dir/file*"} {
		if _, err := logicalPath(name, false); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("logicalPath(%q) error = %v", name, err)
		}
	}
	for input, want := range map[error]error{fs.ErrNotExist: storagecore.ErrNotFound, fs.ErrPermission: storagecore.ErrForbidden} {
		if err := wrapError(input); !errors.Is(err, input) || !errors.Is(err, want) {
			t.Fatalf("wrapError(%v) = %v", input, err)
		}
	}
}

// TestSetupFailureClosesTransport checks that a failed negotiation releases the socket.
func TestSetupFailureClosesTransport(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	deadline := time.Now().Add(5 * time.Second)
	if err := listener.(*net.TCPListener).SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(deadline); err != nil {
			done <- err
			return
		}
		var header [4]byte
		if _, err := io.ReadFull(conn, header[:]); err != nil {
			done <- err
			return
		}
		size := binary.BigEndian.Uint32(header[:])
		if size < 64 {
			done <- fmt.Errorf("negotiate request size = %d; want at least 64", size)
			return
		}
		var packet [64]byte
		if _, err := io.ReadFull(conn, packet[:]); err != nil {
			done <- err
			return
		}
		if _, err := io.CopyN(io.Discard, conn, int64(size)-64); err != nil {
			done <- err
			return
		}
		// Preserve the message ID in a valid response header but omit the negotiation body.
		binary.LittleEndian.PutUint32(packet[16:20], 1)
		binary.BigEndian.PutUint32(header[:], uint32(len(packet)))
		if _, err := conn.Write(append(header[:], packet[:]...)); err != nil {
			done <- err
			return
		}
		var extra [1]byte
		n, err := conn.Read(extra[:])
		if n != 0 || !errors.Is(err, io.EOF) {
			done <- fmt.Errorf("client transport after failed negotiation: read %d bytes, error %v; want EOF", n, err)
			return
		}
		done <- nil
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = open(ctx, Config{Address: listener.Addr().String(), Share: "data", User: "storage", Password: "example"}.ResolvedConfig())
	if err == nil || ctx.Err() != nil {
		t.Fatalf("setup error = %v, context = %v", err, ctx.Err())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestDefaultContextValidatesPaths exercises the nil-context route without a server.
func TestDefaultContextValidatesPaths(t *testing.T) {
	disk := &driver{}
	if err := disk.Put(nil, "../escape", nil); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Put with nil context = %v", err)
	}
	if _, _, _, err := disk.target(context.Background(), "file:stream", false); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("alternate data stream path = %v", err)
	}
}

// TestConnectionRefused reports transport errors when no SMB server is listening.
func TestConnectionRefused(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = New(context.Background(), Config{Address: addr, Share: "backups", User: "storage", Password: "example"})
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "dial" {
		t.Fatalf("New error = %v", err)
	}
}
