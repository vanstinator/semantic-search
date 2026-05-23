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
	// maxRetries bounds how many times a single embed request is re-sent
	// after a 429 or transient failure before the call gives up.
	maxRetries = 6
)

type Client struct {
	apiKey   string
	endpoint string
	model    string
	dims     int
	maxRPM   int
	http     *http.Client
	// limiter paces and retries outbound requests; see ratelimit.go. It is
	// shared across every concurrent Embed call on this client.
	limiter *adaptiveLimiter
}

type Option func(*Client)

func WithEndpoint(url string) Option { return func(c *Client) { c.endpoint = url } }
func WithModel(model string) Option  { return func(c *Client) { c.model = model } }
func WithDimensions(dims int) Option { return func(c *Client) { c.dims = dims } }
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) { c.http = h }
}

// WithMaxRPM caps the adaptive limiter's requests-per-minute ceiling. The
// limiter still ramps up to it gradually and backs off below it on 429s —
// this only bounds how high it may probe. Defaults to defaultMaxRPM.
func WithMaxRPM(rpm int) Option { return func(c *Client) { c.maxRPM = rpm } }

func New(apiKey string, opts ...Option) (*Client, error) {
	if apiKey == "" {
		return nil, errors.New("voyage: api key required")
	}
	c := &Client{
		apiKey:   apiKey,
		endpoint: defaultEndpoint,
		model:    defaultModel,
		dims:     defaultDims,
		maxRPM:   defaultMaxRPM,
		http:     &http.Client{Timeout: 60 * time.Second},
	}
	for _, opt := range opts {
		opt(c)
	}
	c.limiter = newAdaptiveLimiter(
		rpmToLimit(aimdStartRPM),
		rpmToLimit(aimdMinRPM),
		rpmToLimit(c.maxRPM),
	)
	return c, nil
}

func (c *Client) Dimensions() int   { return c.dims }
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
//
// Embed is safe to call concurrently from many goroutines: the client's
// shared adaptive limiter throttles the aggregate request rate to what
// Voyage will accept and retries past transient failures and 429s, so
// callers can fan out embedding work without coordinating among themselves.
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

	raw, err := c.post(ctx, payload)
	if err != nil {
		return nil, err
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

// post sends payload to the embeddings endpoint and returns the body of the
// first 2xx response. Every attempt is paced through the adaptive limiter.
// A 429 throttles the limiter and is retried after the server's Retry-After
// delay; 5xx and transient network errors are retried with exponential
// backoff; any other non-2xx status is returned immediately as an error.
func (c *Client) post(ctx context.Context, payload []byte) ([]byte, error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		if err := c.limiter.wait(ctx); err != nil {
			return nil, err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("voyage: build request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.apiKey)

		delay := backoff(attempt)
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("voyage: do request: %w", err)
		} else {
			raw, readErr := io.ReadAll(resp.Body)
			resp.Body.Close()
			switch {
			case readErr != nil:
				lastErr = fmt.Errorf("voyage: read response: %w", readErr)
			case resp.StatusCode/100 == 2:
				c.limiter.onSuccess()
				return raw, nil
			case resp.StatusCode == http.StatusTooManyRequests:
				c.limiter.onRateLimited()
				lastErr = responseError(resp.Status, raw)
				delay = retryAfterHeader(resp.Header, delay)
			case resp.StatusCode/100 == 5:
				lastErr = responseError(resp.Status, raw)
			default:
				return nil, responseError(resp.Status, raw)
			}
		}

		if attempt >= maxRetries {
			return nil, fmt.Errorf("voyage: gave up after %d attempts: %w", attempt+1, lastErr)
		}
		if err := sleepCtx(ctx, delay); err != nil {
			return nil, err
		}
	}
}

// responseError formats a non-2xx Voyage response, preferring the API's
// structured "detail" message over the raw body.
func responseError(status string, raw []byte) error {
	var e errorBody
	if json.Unmarshal(raw, &e) == nil && e.Detail != "" {
		return fmt.Errorf("voyage: %s: %s", status, e.Detail)
	}
	return fmt.Errorf("voyage: %s: %s", status, string(raw))
}
