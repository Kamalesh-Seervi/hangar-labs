// Package llmhttp is the HTTP plumbing shared by hangar's model API clients
// (OpenAI-compatible, Anthropic, Gemini): retries with backoff, error
// messages and hints, response size limits and server-sent events.
package llmhttp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/retry"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/version"
)

// Limits on what is read from a server.
const (
	MaxResponseBytes = 32 << 20
	MaxEventBytes    = 8 << 20
	maxErrorBytes    = 64 << 10
)

// Client sends requests to one API.
type Client struct {
	// Provider is the configured provider name, used in errors and hints.
	Provider string
	// BaseURL is prefixed to request paths.
	BaseURL string
	HTTP    *http.Client
	// MaxRetries retries rate limits, server errors and failed connections.
	MaxRetries int
	// Header sets per-attempt headers such as credentials; it may refresh
	// a token. An error ends the request.
	Header func(ctx context.Context, h http.Header) error
	// Status refines the status of an error response, for APIs that report
	// a bad credential as 400. Optional.
	Status func(status int, msg string) int
	// AuthHint replaces the 'hangar ai login' hint on 401 responses.
	AuthHint string
}

// StatusError is a failed attempt: a response with an error status, or a
// connection failure (Status 0).
type StatusError struct {
	Status int
	Msg    string
	Err    error
}

func (e *StatusError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "HTTP " + strconv.Itoa(e.Status) + ": " + e.Msg
}

func (e *StatusError) Unwrap() error { return e.Err }

// Retryable reports whether a failed attempt may be retried: connection
// failures, rate limits and server errors (including Anthropic's 529).
func Retryable(err error) bool {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Status == 0 || se.Status == http.StatusTooManyRequests || se.Status >= 500
	}
	return false
}

// Do sends a request and returns a successful response, whose body the
// caller must close. Failures become errdefs errors with hints.
func (c *Client) Do(ctx context.Context, method, path string, body []byte, stream bool) (*http.Response, error) {
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	var resp *http.Response
	policy := retry.Policy{Initial: time.Second, Max: 8 * time.Second, MaxAttempts: max(c.MaxRetries, 0) + 1, Retryable: Retryable}
	err := retry.Do(ctx, policy, func(ctx context.Context) error {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
		if err != nil {
			return retry.Permanent(err)
		}
		req.Header.Set("User-Agent", "hangar/"+version.Get().Version)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if stream {
			req.Header.Set("Accept", "text/event-stream")
		} else {
			req.Header.Set("Accept", "application/json")
		}
		if c.Header != nil {
			if err := c.Header(ctx, req.Header); err != nil {
				return retry.Permanent(err)
			}
		}
		r, err := hc.Do(req)
		if err != nil {
			return &StatusError{Err: err}
		}
		if r.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(r.Body, maxErrorBytes))
			_ = r.Body.Close()
			msg := ErrorMessage(raw)
			if msg == "" {
				msg = http.StatusText(r.StatusCode)
			}
			status := r.StatusCode
			if c.Status != nil {
				status = c.Status(status, msg)
			}
			return &StatusError{Status: status, Msg: msg}
		}
		resp = r
		return nil
	})
	if err != nil {
		var se *StatusError
		if errors.As(err, &se) {
			return nil, c.Error(se.Status, se.Msg, err)
		}
		return nil, c.Error(0, "", err)
	}
	return resp, nil
}

// GetJSON fetches path and decodes the JSON response into v.
func (c *Client) GetJSON(ctx context.Context, path string, v any) error {
	resp, err := c.Do(ctx, http.MethodGet, path, nil, false)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return c.Decode(resp, v)
}

// PostJSON encodes v and posts it.
func (c *Client) PostJSON(ctx context.Context, path string, v any, stream bool) (*http.Response, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, errdefs.Wrap(errdefs.KindInternal, fmt.Errorf("%s: encoding the request: %w", c.Provider, err))
	}
	return c.Do(ctx, http.MethodPost, path, body, stream)
}

// Decode reads a JSON response body into v. The caller closes the body.
func (c *Client) Decode(resp *http.Response, v any) error {
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxResponseBytes)).Decode(v); err != nil {
		return c.Error(0, "", fmt.Errorf("decoding the response: %w", err))
	}
	return nil
}

// Error converts a failure into an errdefs error. Errors that already have
// a kind (cancellation, errors returned by stream handlers) pass through.
func (c *Client) Error(status int, msg string, err error) error {
	if status == 0 && err != nil && errdefs.KindOf(err) != errdefs.KindUnknown {
		return err
	}
	return llm.HTTPErrorHint(c.Provider, status, msg, err, c.AuthHint)
}

// ErrorMessage extracts the message of an error body: {"error": {"message"}}
// (OpenAI, Anthropic, Gemini, LiteLLM, Ollama), {"error": "..."},
// {"message": "..."} (vLLM), {"detail": "..."}, a JSON array of those
// (Gemini streams), or the raw text.
func ErrorMessage(raw []byte) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '[' {
		var arr []json.RawMessage
		if json.Unmarshal(raw, &arr) == nil && len(arr) > 0 {
			if msg := objectMessage(arr[0]); msg != "" {
				return msg
			}
		}
	}
	if msg := objectMessage(raw); msg != "" {
		return msg
	}
	return string(raw)
}

func objectMessage(raw []byte) string {
	var body struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
		Detail  json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}
	var s string
	if len(body.Error) > 0 {
		var e struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body.Error, &e) == nil && e.Message != "" {
			return e.Message
		}
		if json.Unmarshal(body.Error, &s) == nil && s != "" {
			return s
		}
	}
	if body.Message != "" {
		return body.Message
	}
	if len(body.Detail) > 0 && json.Unmarshal(body.Detail, &s) == nil && s != "" {
		return s
	}
	return ""
}

// ErrStop ends Events early without an error.
var ErrStop = errors.New("stop reading events")

// Events reads a server-sent event stream, calling fn with each event's
// name ("" if unnamed) and data, which is valid only during the call. Each
// data line is delivered on its own: the model APIs put one JSON document
// per line, and this tolerates servers that omit the blank line between
// events. Errors from fn are returned as they are; fn returns ErrStop to
// end early.
func Events(r io.Reader, fn func(event string, data []byte) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), MaxEventBytes)
	event := ""
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			event = ""
			continue
		}
		if line[0] == ':' {
			continue // comment or keep-alive
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimSpace(value)
		switch string(field) {
		case "event":
			event = string(value)
		case "data":
			if err := fn(event, value); err != nil {
				if errors.Is(err, ErrStop) {
					return nil
				}
				return err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("reading the stream: %w", err)
	}
	return nil
}

// TrimBase normalizes a configured base URL: no trailing slash, and the
// given API-version suffix (such as "/v1") removed so it is added once.
func TrimBase(base, suffix string) string {
	base = strings.TrimRight(base, "/")
	if suffix != "" {
		base = strings.TrimSuffix(base, suffix)
	}
	return base
}
