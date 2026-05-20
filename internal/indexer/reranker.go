package indexer

import "context"

// Reranker scores candidate documents against a query and returns the top
// matches. It's the second stage of two-stage retrieval: the vector index
// casts a wide net cheaply, the reranker picks the best from that pool with
// a more expensive cross-encoder.
//
// Return shape is two parallel slices (rather than a struct) so any
// implementation that takes/returns builtin types satisfies the interface
// without importing this package — mirroring the Embedder convention above.
type Reranker interface {
	// Rerank scores each document against the query and returns up to topK
	// results, sorted by relevance descending. indexes[j] refers back to the
	// original documents slice; scores[j] is the relevance score.
	Rerank(ctx context.Context, query string, documents []string, topK int) (indexes []int, scores []float64, err error)

	// ModelName returns a stable identifier (e.g. "rerank-2.5") for logs.
	ModelName() string
}
