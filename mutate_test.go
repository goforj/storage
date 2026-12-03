package storage

import (
	"context"
	"errors"
	"testing"
)

type entryMutationDisk struct {
	stubFS
	entry Entry
	to    string
}

// DeleteEntry records the exact entry sent by the public helper.
func (d *entryMutationDisk) DeleteEntry(_ context.Context, entry Entry) error {
	d.entry = entry
	return nil
}

// MoveEntry records the exact source kind and destination.
func (d *entryMutationDisk) MoveEntry(_ context.Context, entry Entry, to string) error {
	d.entry, d.to = entry, to
	return nil
}

// TestEntryMutationDispatch checks optional support and preserves the caller's entry kind.
func TestEntryMutationDispatch(t *testing.T) {
	entry := Entry{Path: "reports", IsDir: true}
	disk := &entryMutationDisk{}
	if err := DeleteEntry(t.Context(), disk, entry); err != nil || disk.entry != entry {
		t.Fatalf("delete %v: %v", disk.entry, err)
	}
	entry.IsDir = false
	if err := MoveEntry(t.Context(), disk, entry, "archive"); err != nil || disk.entry != entry || disk.to != "archive" {
		t.Fatalf("move %v to %q: %v", disk.entry, disk.to, err)
	}

	if err := DeleteEntry(t.Context(), stubFS{}, entry); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported delete: %v", err)
	}
	if err := MoveEntry(t.Context(), stubFS{}, entry, "archive"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported move: %v", err)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := DeleteEntry(canceled, disk, entry); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled delete: %v", err)
	}
	if err := MoveEntry(canceled, disk, entry, "archive"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled move: %v", err)
	}
}
