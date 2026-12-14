package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// BodyLimit is how much of a response body is recorded.
const BodyLimit = 2 << 10

// Request is one HTTP request to the app.
type Request struct {
	Method  string
	Path    string
	Headers map[string]string
	Body    string
}

// Response is what the app answered.
type Response struct {
	Status  int
	Body    string // the first BodyLimit bytes
	Err     error  // a transport error or timeout; Status is 0
	Timeout bool
	At      time.Time // when the response (or error) arrived
}

// Client sends requests to the app.
type Client struct {
	BaseURL string
	Timeout time.Duration
	http    *http.Client
}

// NewClient returns a client for the app at baseURL.
func NewClient(baseURL string, timeout time.Duration) *Client {
	tr := &http.Transport{
		Proxy:               nil,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     30 * time.Second,
	}
	return &Client{BaseURL: baseURL, Timeout: timeout, http: &http.Client{Transport: tr}}
}

// URL joins the base URL and a request path.
func (c *Client) URL(path string) string {
	base := strings.TrimRight(c.BaseURL, "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return base + path
}

// Send sends r with the client's timeout (AC2.4).
func (c *Client) Send(ctx context.Context, r Request) Response {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	method := r.Method
	if method == "" {
		method = http.MethodPost
	}
	var body io.Reader = http.NoBody
	if r.Body != "" {
		body = strings.NewReader(r.Body)
	}
	u := c.URL(r.Path)
	if _, err := url.Parse(u); err != nil {
		return Response{Err: err, At: time.Now()}
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return Response{Err: err, At: time.Now()}
	}
	for k, v := range r.Headers {
		if strings.EqualFold(k, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		timeout := errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)
		return Response{Err: err, Timeout: timeout, At: time.Now()}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, BodyLimit))
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return Response{Status: resp.StatusCode, Body: string(b), At: time.Now()}
}

// CloseIdle closes idle keep-alive connections.
func (c *Client) CloseIdle() { c.http.CloseIdleConnections() }
