package storage

import (
	"context"
	"errors"
	"testing"
)

type listPageFixture struct {
	stubFS
	list func(context.Context, string) ([]Entry, error)
}

// List makes fallback reads observable without implementing a second driver.
func (d listPageFixture) List(ctx context.Context, path string) ([]Entry, error) {
	return d.list(ctx, path)
}

type nativePageFixture struct {
	stubFS
	page   func(context.Context, string, int, int) (ListPageResult, error)
	cursor func(context.Context, string, string, int) (CursorPage, error)
}

// ListPage delegates to the configured offset page operation.
func (d nativePageFixture) ListPage(ctx context.Context, path string, offset, limit int) (ListPageResult, error) {
	return d.page(ctx, path, offset, limit)
}

// ListCursorPage delegates to the configured cursor page operation.
func (d nativePageFixture) ListCursorPage(ctx context.Context, path, cursor string, limit int) (CursorPage, error) {
	return d.cursor(ctx, path, cursor, limit)
}

// TestPaginationHelpers verifies native dispatch and paging on a disk that only lists.
func TestPaginationHelpers(t *testing.T) {
	ctx := t.Context()
	disk := listPageFixture{list: func(got context.Context, path string) ([]Entry, error) {
		if got != ctx || path != "docs" {
			t.Fatalf("List received context %v and path %q", got, path)
		}
		return []Entry{{Path: "docs/a"}, {Path: "docs/b"}, {Path: "docs/c"}}, nil
	}}
	page, err := ListPage(ctx, disk, "docs", 1, 1)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Path != "docs/b" || !page.HasMore {
		t.Fatalf("fallback page = %+v, %v", page, err)
	}
	if _, err := ListCursorPage(ctx, disk, "docs", "", 1); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("cursor on disk without support = %v", err)
	}

	native := nativePageFixture{
		page: func(got context.Context, path string, offset, limit int) (ListPageResult, error) {
			if got != ctx || path != "docs" || offset != 2 || limit != 5 {
				t.Fatalf("native page received %v, %q, %d, %d", got, path, offset, limit)
			}
			return ListPageResult{Offset: offset, Limit: limit, Entries: []Entry{{Path: "docs/native"}}}, nil
		},
		cursor: func(got context.Context, path, cursor string, limit int) (CursorPage, error) {
			if got != ctx || path != "docs" || cursor != "token" || limit != 5 {
				t.Fatalf("native cursor received %v, %q, %q, %d", got, path, cursor, limit)
			}
			return CursorPage{NextCursor: "next"}, nil
		},
	}
	page, err = ListPage(ctx, native, "docs", 2, 5)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Path != "docs/native" {
		t.Fatalf("native page = %+v, %v", page, err)
	}
	cursor, err := ListCursorPage(ctx, native, "docs", "token", 5)
	if err != nil || cursor.NextCursor != "next" {
		t.Fatalf("cursor page = %+v, %v", cursor, err)
	}
}

// TestPaginationErrors verifies cancellation before backend access and fallback error propagation.
func TestPaginationErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	disk := nativePageFixture{}
	if _, err := ListPage(ctx, disk, "", 0, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled offset page = %v", err)
	}
	if _, err := ListCursorPage(ctx, disk, "", "", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled cursor page = %v", err)
	}
	want := errors.New("list failed")
	fallback := listPageFixture{list: func(context.Context, string) ([]Entry, error) {
		return nil, want
	}}
	if _, err := ListPage(t.Context(), fallback, "", 0, 1); !errors.Is(err, want) {
		t.Fatalf("fallback error = %v", err)
	}
}
