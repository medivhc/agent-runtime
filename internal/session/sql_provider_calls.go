package session

import (
	"context"

	"github.com/medivhc/agent-runtime/internal/store"
)

// InsertProviderCall implements ProviderCallWriter.
func (r *SQLRepository) InsertProviderCall(ctx context.Context, row store.ProviderCallRow) error {
	return r.st.InsertProviderCall(ctx, row)
}

// FinishProviderCall implements ProviderCallWriter.
func (r *SQLRepository) FinishProviderCall(ctx context.Context, row store.ProviderCallRow) error {
	return r.st.FinishProviderCall(ctx, row)
}

var _ ProviderCallWriter = (*SQLRepository)(nil)
