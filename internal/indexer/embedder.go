package indexer

import "context"

// Input types tell the embedder whether text is being indexed (a document)
// or used to retrieve documents (a query). Some embedders — voyage-code-3
// included — produce better results when given this hint. Untyped string
// constants so any implementation taking a plain string satisfies Embedder.
const (
	InputDocument = "document"
	InputQuery    = "query"
)

// Embedder produces dense vector embeddings for text inputs. Implementations
// live in internal/embedder/<provider>; the interface lives here because this
// package is the caller.
type Embedder interface {
	// Embed returns one vector per input, in the same order as the inputs.
	Embed(ctx context.Context, inputs []string, inputType string) ([][]float32, error)

	// Dimensions returns the embedding vector length. The vector column in the
	// chunks table must be sized to match.
	Dimensions() int

	// ModelName returns a stable identifier (e.g. "voyage-code-3") recorded
	// alongside each chunk so we can detect mismatches and re-embed selectively.
	ModelName() string
}
