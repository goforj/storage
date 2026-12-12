package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"goforj.dev/storage"
	"goforj.dev/storage/driver/localstorage"
)

// main runs a local streaming write and read.
func main() {
	if err := run(context.Background(), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run keeps the temporary disk alive until the stream closes.
func run(ctx context.Context, output io.Writer) (err error) {
	root, err := os.MkdirTemp("", "storage-stream-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()

	disk, err := localstorage.New(ctx, localstorage.Config{Root: root})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, disk.Close()) }()

	if err := storage.WriteStream(ctx, disk, "notes/hello.txt", strings.NewReader("hello from storage\n")); err != nil {
		return err
	}

	// A bounded whole-file read rejects files that exceed the caller's budget.
	if _, err := storage.GetWithLimit(ctx, disk, "notes/hello.txt", 4); !errors.Is(err, storage.ErrTooLarge) {
		return fmt.Errorf("expected a size error, got %v", err)
	}

	// Stream the file to the caller without buffering the whole read.
	reader, err := storage.ReadStream(ctx, disk, "notes/hello.txt")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, reader.Close()) }()

	_, err = io.Copy(output, reader)
	return err
}
