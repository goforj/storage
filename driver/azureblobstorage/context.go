package azureblobstorage

import "context"

// normalizeContext keeps operations usable with a nil caller context.
func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
