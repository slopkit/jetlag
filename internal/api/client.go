package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
)

// Client runs Jetlag operations against a Jetlag server. It implements
// control.Controller, so the CLI can use a server or a local Service
// interchangeably.
type Client struct {
	// BaseURL is the server, such as http://127.0.0.1:7420.
	BaseURL string
	// Token is the bearer token, if the server wants one.
	Token string
	// HTTP is the client to use. The default has a 60 second timeout.
	HTTP *http.Client
}

var _ control.Controller = (*Client)(nil)

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second}
}

// Resolve implements control.Controller.
func (c *Client) Resolve(ctx context.Context, req control.TargetRequest) (*control.Resolution, error) {
	var out control.Resolution
	if err := c.do(ctx, http.MethodGet, "/v1/resolve?target="+url.QueryEscape(req.Target), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Status implements control.Controller.
func (c *Client) Status(ctx context.Context, req control.TargetRequest) (*control.Result, error) {
	return c.result(ctx, http.MethodGet, "/v1/status?target="+url.QueryEscape(req.Target), nil)
}

// Shift implements control.Controller.
func (c *Client) Shift(ctx context.Context, req control.ShiftRequest) (*control.Result, error) {
	return c.result(ctx, http.MethodPost, "/v1/shift", req)
}

// Freeze implements control.Controller.
func (c *Client) Freeze(ctx context.Context, req control.FreezeRequest) (*control.Result, error) {
	return c.result(ctx, http.MethodPost, "/v1/freeze", req)
}

// Unfreeze implements control.Controller.
func (c *Client) Unfreeze(ctx context.Context, req control.TargetRequest) (*control.Result, error) {
	return c.result(ctx, http.MethodPost, "/v1/unfreeze", req)
}

// Advance implements control.Controller.
func (c *Client) Advance(ctx context.Context, req control.AdvanceRequest) (*control.Result, error) {
	return c.result(ctx, http.MethodPost, "/v1/advance", req)
}

// Reset implements control.Controller.
func (c *Client) Reset(ctx context.Context, req control.TargetRequest) (*control.Result, error) {
	return c.result(ctx, http.MethodPost, "/v1/reset", req)
}

func (c *Client) result(ctx context.Context, method, path string, body any) (*control.Result, error) {
	var out control.Result
	if err := c.do(ctx, method, path, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// do sends a request and decodes the body into out. A response carrying an
// "error" object becomes a *control.Error. Statuses 207, 403 and 500 with a
// Result body are not errors: the Result says what failed.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("jetlag server: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("jetlag server: reading response: %w", err)
	}
	var env struct {
		Error *control.Error `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Error != nil {
		return env.Error
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusMultiStatus &&
		resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusInternalServerError {
		return fmt.Errorf("jetlag server: unexpected status %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("jetlag server: bad response (%s): %w", resp.Status, err)
	}
	return nil
}
