package diskassert_test

import (
	"testing"

	"goforj.dev/storage"
	"goforj.dev/storage/driver/memorystorage"
	"goforj.dev/storage/storagetest/diskassert"
)

// TestReceipt checks the final file and verifies that no draft remains.
func TestReceipt(t *testing.T) {
	disk, err := storage.Build(t.Context(), memorystorage.Config{})
	if err != nil {
		t.Fatal(err)
	}
	files := diskassert.New(t, "receipts", disk)
	files.RequireMissing("invoice.txt")

	want := []byte("Paid")
	if err := disk.Put(t.Context(), "invoice.txt", want); err != nil {
		t.Fatal(err)
	}
	files.RequireExists("invoice.txt").
		RequireContent("invoice.txt", want)

	files.AssertMissing("draft.txt")
}
