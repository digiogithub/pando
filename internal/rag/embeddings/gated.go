package embeddings

import (
	"context"
	"fmt"

	"github.com/digiogithub/pando/internal/hostgate"
)

// gatedEmbedder asks the host's start-up gate before every backend call. With
// no gate the check is one atomic load.
type gatedEmbedder struct{ Embedder }

// gateError marks a refusal as an unavailable backend, which it is for the
// indexers: they stop the batch and retry later instead of recording every
// remaining document as failed.
func gateError(ctx context.Context) error {
	if err := hostgate.Check(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrBackendUnavailable, err)
	}
	return nil
}

func (g gatedEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if err := gateError(ctx); err != nil {
		return nil, err
	}
	return g.Embedder.EmbedDocuments(ctx, texts)
}

func (g gatedEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	if err := gateError(ctx); err != nil {
		return nil, err
	}
	return g.Embedder.EmbedQuery(ctx, text)
}
