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
	defaultEndpoint = "https://api.voyageai.com/v1/embeddings"
	defaultModel    = "voyage-code-3"
	defaultDims     = 1024
	maxBatch        = 128
)

type Client struct {
	apiKey   string
	endpoint string
	model    string
	dims     int
	http     *http.Client
}

type Option func(*Client)

func WithEndpoint(url string) Option   { return func(c *Client) { c.endpoint = url } }
func WithModel(model string) Option    { return func(c *Client) { c.model = model } }
func WithDimensions(dims int) Option   { return func(c *Client) { c.dims = dims } }
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) { c.http = h }
}

func New(apiKey string, opts ...Option) (*Client, error) {
	if apiKey == "" {
		return nil, errors.New("voyage: api key required")
	}
	c := &Client{
		apiKey:   apiKey,
		endpoint: defaultEndpoint,
		model:    defaultModel,
		dims:     defaultDims,
		http:     &http.Client{Timeout: 60 * time.Second},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

func (c *Client) Dimensions() int  { return c.dims }
func (c *Client) ModelName() string { return c.model }

type requestBody struct {
	Input           []string `json:"input"`
	Model           string   `json:"model"`
	InputType       string   `json:"input_type,omitempty"`
	OutputDimension int      `json:"output_dimension,omitempty"`
}

type responseBody struct {
	Data []struct {
		Embedding []float32 `json:"embedding"`
		Index     int       `json:"index"`
	} `json:"data"`
}

type errorBody struct {
	Detail string `json:"detail"`
}

// Embed implements indexer.Embedder. inputType is passed through as-is — the
// caller is responsible for using the documented values ("document"/"query").
func (c *Client) Embed(ctx context.Context, inputs []string, inputType string) ([][]float32, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	if len(inputs) > maxBatch {
		return nil, fmt.Errorf("voyage: batch size %d exceeds max %d", len(inputs), maxBatch)
	}

	body := requestBody{
		Input:           inputs,
		Model:           c.model,
		InputType:       inputType,
		OutputDimension: c.dims,
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("voyage: marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("voyage: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("voyage: do request: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("voyage: read response: %w", err)
	}

	if resp.StatusCode/100 != 2 {
		var e errorBody
		_ = json.Unmarshal(raw, &e)
		if e.Detail != "" {
			return nil, fmt.Errorf("voyage: %s: %s", resp.Status, e.Detail)
		}
		return nil, fmt.Errorf("voyage: %s: %s", resp.Status, string(raw))
	}

	var parsed responseBody
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("voyage: parse response: %w", err)
	}
	if len(parsed.Data) != len(inputs) {
		return nil, fmt.Errorf("voyage: expected %d embeddings, got %d", len(inputs), len(parsed.Data))
	}

	out := make([][]float32, len(inputs))
	for _, d := range parsed.Data {
		if d.Index < 0 || d.Index >= len(out) {
			return nil, fmt.Errorf("voyage: response index %d out of range", d.Index)
		}
		if len(d.Embedding) != c.dims {
			return nil, fmt.Errorf("voyage: expected dim %d, got %d", c.dims, len(d.Embedding))
		}
		out[d.Index] = d.Embedding
	}
	return out, nil
}
