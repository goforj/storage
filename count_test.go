package storage

import (
	"context"
	"errors"
	"testing"
)

type countingDisk struct {
	entries []Entry
}

// Walk passes the caller context to the test traversal.
func (d *countingDisk) Walk(ctx context.Context, _ string, visit func(Entry) error) error {
	for _, entry := range d.entries {
		if err := visit(entry); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// TestCountFiles verifies context and recursive count behavior for a minimal walker.
func TestCountFiles(t *testing.T) {
	disk := &countingDisk{entries: []Entry{{Path: "folder", IsDir: true}, {Path: "folder/a.txt"}}}
	if count, err := CountFiles(context.Background(), disk, ""); err != nil || count != 1 {
		t.Fatalf("CountFiles = %d, %v", count, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CountFiles(ctx, disk, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("CountFiles error = %v, want context.Canceled", err)
	}
	if _, err := CountFiles(context.Background(), (*countingDisk)(nil), ""); err == nil {
		t.Fatal("CountFiles accepted a nil disk")
	}
}

// TestPaginateEntries verifies the public pagination facade clamps and isolates results.
func TestPaginateEntries(t *testing.T) {
	entries := []Entry{{Path: "a"}, {Path: "b"}, {Path: "c"}}
	page := PaginateEntries(entries, -4, 2)
	if page.Offset != 0 || page.Limit != 2 || !page.HasMore || len(page.Entries) != 2 {
		t.Fatalf("PaginateEntries result = %+v", page)
	}
	page.Entries[0].Path = "changed"
	if entries[0].Path != "a" {
		t.Fatalf("PaginateEntries mutated caller entries = %+v", entries)
	}
}
