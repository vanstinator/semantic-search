package voyage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	defaultRerankEndpoint = "https://api.voyageai.com/v1/rerank"
	defaultRerankModel    = "rerank-2.5"
	// Voyage's reranker accepts at most 1,000 documents per request.
	maxRerankBatch = 1000
)

// Reranker calls Voyage's /v1/rerank endpoint. It is a separate type from
// the embedding Client because the two APIs share only the API key — the
// request/response shapes, endpoints, and tunables are distinct.
type Reranker struct {
	apiKey   string
	endpoint string
	model    string
	http     *http.Client
}

type RerankerOption func(*Reranker)

func WithRerankEndpoint(url string) RerankerOption { return func(r *Reranker) { r.endpoint = url } }
func WithRerankModel(model string) RerankerOption  { return func(r *Reranker) { r.model = model } }
func WithRerankHTTPClient(h *http.Client) RerankerOption {
	return func(r *Reranker) { r.http = h }
}

func NewReranker(apiKey string, opts ...RerankerOption) (*Reranker, error) {
	if apiKey == "" {
		return nil, errors.New("voyage: api key required")
	}
	r := &Reranker{
		apiKey:   apiKey,
		endpoint: defaultRerankEndpoint,
		model:    defaultRerankModel,
		http:     &http.Client{Timeout: 60 * time.Second},
	}
	for _, opt := range opts {
		opt(r)
	}
	return r, nil
}

func (r *Reranker) ModelName() string { return r.model }

type rerankRequest struct {
	Query           string   `json:"query"`
	Documents       []string `json:"documents"`
	Model           string   `json:"model"`
	TopK            int      `json:"top_k,omitempty"`
	ReturnDocuments bool     `json:"return_documents"`
	Truncation      bool     `json:"truncation"`
}

type rerankResponse struct {
	Data []struct {
		Index          int     `json:"index"`
		RelevanceScore float64 `json:"relevance_score"`
	} `json:"data"`
}

// Rerank implements indexer.Reranker. Documents are sent verbatim — the
// caller picks the representative text (for code chunks, the chunk body
// with the same file/symbol header used at embedding time).
func (r *Reranker) Rerank(ctx context.Context, query string, documents []string, topK int) ([]int, []float64, error) {
	if len(documents) == 0 {
		return nil, nil, nil
	}
	if len(documents) > maxRerankBatch {
		return nil, nil, fmt.Errorf("voyage: rerank batch size %d exceeds max %d", len(documents), maxRerankBatch)
	}
	if topK <= 0 {
		topK = len(documents)
	}

	body := rerankRequest{
		Query:           query,
		Documents:       documents,
		Model:           r.model,
		TopK:            topK,
		ReturnDocuments: false,
		Truncation:      true,
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, nil, fmt.Errorf("voyage: marshal rerank request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, nil, fmt.Errorf("voyage: build rerank request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.apiKey)

	resp, err := r.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("voyage: do rerank request: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("voyage: read rerank response: %w", err)
	}

	if resp.StatusCode/100 != 2 {
		var e errorBody
		_ = json.Unmarshal(raw, &e)
		if e.Detail != "" {
			return nil, nil, fmt.Errorf("voyage: rerank %s: %s", resp.Status, e.Detail)
		}
		return nil, nil, fmt.Errorf("voyage: rerank %s: %s", resp.Status, string(raw))
	}

	var parsed rerankResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, nil, fmt.Errorf("voyage: parse rerank response: %w", err)
	}

	// Voyage returns results sorted by relevance descending already; we
	// trust that ordering rather than re-sorting on the client.
	indexes := make([]int, len(parsed.Data))
	scores := make([]float64, len(parsed.Data))
	for j, d := range parsed.Data {
		if d.Index < 0 || d.Index >= len(documents) {
			return nil, nil, fmt.Errorf("voyage: rerank response index %d out of range", d.Index)
		}
		indexes[j] = d.Index
		scores[j] = d.RelevanceScore
	}
	return indexes, scores, nil
}
