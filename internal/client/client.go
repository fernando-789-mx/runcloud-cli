// Package client talks to the RunCloud API.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Error kinds, also used as the "kind" field of CLI error output.
const (
	KindAuth       = "auth"
	KindForbidden  = "forbidden"
	KindNotFound   = "not_found"
	KindValidation = "validation"
	KindRateLimit  = "rate_limited"
	KindServer     = "server_error"
	KindNetwork    = "network"
	KindHTTP       = "http_error"
)

// APIError is a failed request.
type APIError struct {
	Kind    string
	Status  int
	Message string
	Details any

	retryAfter int // seconds, from the Retry-After header of a 429
}

func (e *APIError) Error() string {
	if e.Status == 0 {
		return e.Message
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
}

// Response is a successful (2xx) reply.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Client is a RunCloud API client. The zero value is not usable; call New.
type Client struct {
	baseURL   string
	token     string
	http      *http.Client
	UserAgent string
	// Sleep waits between rate-limit retries. Tests replace it.
	Sleep func(context.Context, time.Duration) error
	// MaxRetries is how many times a 429 is retried.
	MaxRetries int
}

// New builds a client. hc may be nil.
func New(baseURL, token string, hc *http.Client) *Client {
	if hc == nil {
		// Proxy is nil on purpose: honouring HTTPS_PROXY and friends would let
		// whoever controls the environment route the token through their host.
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
		hc = &http.Client{Timeout: 60 * time.Second, Transport: tr}
	}
	if hc.CheckRedirect == nil {
		// Never follow a redirect: it could replay the method, body and token elsewhere.
		hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"), token: token, http: hc,
		UserAgent: "runcloud-cli", MaxRetries: 3,
		Sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
}

// URL returns the full address for an already-escaped path and a query.
func (c *Client) URL(path string, query url.Values) string {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

// Do sends one request. path must already be escaped. body is sent as JSON
// when non-nil. A 429 is retried up to MaxRetries times.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body any) (*Response, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	for attempt := 0; ; attempt++ {
		resp, err := c.once(ctx, method, path, query, payload)
		var apiErr *APIError
		if err == nil || !errors.As(err, &apiErr) || apiErr.Kind != KindRateLimit || attempt >= c.MaxRetries {
			return resp, err
		}
		wait := time.Duration(1<<attempt) * time.Second
		if apiErr.retryAfter > 0 {
			wait = time.Duration(apiErr.retryAfter) * time.Second
		}
		if wait > 60*time.Second {
			wait = 60 * time.Second
		}
		if err := c.Sleep(ctx, wait); err != nil {
			return nil, &APIError{Kind: KindNetwork, Message: err.Error()}
		}
	}
}

func (c *Client) once(ctx context.Context, method, path string, query url.Values, payload []byte) (*Response, error) {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL(path, query), rd)
	if err != nil {
		return nil, &APIError{Kind: KindNetwork, Message: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.UserAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &APIError{Kind: KindNetwork, Message: c.scrub(err.Error())}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, &APIError{Kind: KindNetwork, Message: c.scrub(err.Error())}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return &Response{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
	}

	e := &APIError{Status: resp.StatusCode, Kind: kindFor(resp.StatusCode), Message: http.StatusText(resp.StatusCode)}
	var parsed any
	if json.Unmarshal(data, &parsed) == nil && parsed != nil {
		e.Details = parsed
		if m, ok := parsed.(map[string]any); ok {
			if msg, ok := m["message"].(string); ok && msg != "" {
				e.Message = msg
			}
		}
	} else if text := strings.TrimSpace(string(data)); text != "" {
		if len(text) > 500 {
			text = text[:500] + "..."
		}
		e.Details = text
	}
	if e.Kind == KindRateLimit {
		e.retryAfter, _ = strconv.Atoi(resp.Header.Get("Retry-After"))
	}
	return nil, e
}

func (c *Client) scrub(s string) string {
	if c.token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.token, "***")
}

func kindFor(status int) string {
	switch {
	case status == 401:
		return KindAuth
	case status == 403:
		// RunCloud answers 403 for "this cannot be done in the current
		// state" (no git attached, SSL not installed) far more often than
		// for a real permission problem, so it is not reported as a bad token.
		return KindForbidden
	case status == 404:
		return KindNotFound
	case status == 422:
		return KindValidation
	case status == 429:
		return KindRateLimit
	case status >= 500:
		return KindServer
	}
	return KindHTTP
}

// maxPages bounds ListAll so a broken pagination block cannot loop forever.
const maxPages = 500

// ListAll fetches every page of a list endpoint and returns {"data": [...]}
// with the items of all pages. It stops after the first page when the reply
// has no meta.pagination block.
func (c *Client) ListAll(ctx context.Context, path string, query url.Values, perPageParam string, perPage int) ([]byte, error) {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	if perPageParam != "" && perPage > 0 {
		q.Set(perPageParam, strconv.Itoa(perPage))
	}
	all := []json.RawMessage{}
	for page := 1; page <= maxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		resp, err := c.Do(ctx, http.MethodGet, path, q, nil)
		if err != nil {
			return nil, err
		}
		var env struct {
			Data json.RawMessage `json:"data"`
			Meta struct {
				Pagination *struct {
					CurrentPage int `json:"current_page"`
					TotalPages  int `json:"total_pages"`
				} `json:"pagination"`
			} `json:"meta"`
		}
		var items []json.RawMessage
		if json.Unmarshal(resp.Body, &env) != nil || json.Unmarshal(env.Data, &items) != nil {
			if page == 1 {
				return resp.Body, nil // not a list envelope; hand it back untouched
			}
			return nil, &APIError{Kind: KindServer, Status: resp.Status, Message: fmt.Sprintf("page %d of the list was not a list; refusing to return a partial result", page)}
		}
		all = append(all, items...)
		p := env.Meta.Pagination
		if p == nil || len(items) == 0 || p.CurrentPage >= p.TotalPages {
			return json.Marshal(map[string]any{"data": all, "meta": map[string]any{"count": len(all)}})
		}
	}
	return nil, &APIError{Kind: KindServer, Message: fmt.Sprintf("list did not end after %d pages; refusing to return a partial result", maxPages)}
}
