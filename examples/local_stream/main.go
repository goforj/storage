package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/goforj/storage"
	"github.com/goforj/storage/driver/localstorage"
)

// main runs a local streaming write and read.
func main() {
	if err := run(context.Background(), os.Stdout); err != nil {
		log.Fatal(err)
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

	// Use a byte limit when the caller needs the complete file in memory.
	if _, err := storage.GetWithLimit(ctx, disk, "notes/hello.txt", 4); !errors.Is(err, storage.ErrTooLarge) {
		return fmt.Errorf("expected a size error, got %v", err)
	}

	reader, err := storage.ReadStream(ctx, disk, "notes/hello.txt")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, reader.Close()) }()

	_, err = io.Copy(output, reader)
	return err
}
