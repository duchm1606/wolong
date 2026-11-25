package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	viewpkg "github.com/duchoang/wolong/internal/view"
)

type apiClient struct {
	base  string
	token string
	hc    *http.Client
}

func newAPIClient(api, token string) *apiClient {
	return &apiClient{base: strings.TrimRight(api, "/"), token: token, hc: &http.Client{Timeout: 10 * time.Second}}
}

func (c *apiClient) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		var raw []byte
		switch v := body.(type) {
		case []byte:
			raw = v
		default:
			b, err := json.Marshal(body)
			if err != nil {
				return 0, nil, err
			}
			raw = b
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, raw, err
}

type remoteErrorBody struct {
	Error struct {
		Kind    string `json:"kind"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func responseError(status int, raw []byte) error {
	var er remoteErrorBody
	if err := json.Unmarshal(raw, &er); err == nil && er.Error.Message != "" {
		if er.Error.Kind != "" && er.Error.Code != "" {
			return fmt.Errorf("%s %s: %s", printable(er.Error.Kind), printable(er.Error.Code), printable(er.Error.Message))
		}
		return fmt.Errorf("HTTP %d: %s", status, printable(er.Error.Message))
	}
	text := printable(strings.TrimSpace(string(raw)))
	if len(text) > 240 {
		text = text[:240] + "..."
	}
	if text == "" {
		return fmt.Errorf("HTTP %d", status)
	}
	return fmt.Errorf("HTTP %d: %s", status, text)
}

func (c *apiClient) getJSON(ctx context.Context, path string, out any) ([]byte, error) {
	status, raw, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		return nil, responseError(status, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("decode %s response: %w", path, err)
		}
	}
	return raw, nil
}

func (c *apiClient) postJSON(ctx context.Context, path string, body, out any) error {
	status, raw, err := c.do(ctx, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return responseError(status, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s response: %w", path, err)
		}
	}
	return nil
}

func (c *apiClient) fetchView(ctx context.Context) (viewpkg.Doc, []byte, error) {
	var doc viewpkg.Doc
	raw, err := c.getJSON(ctx, "/v1/view", &doc)
	if err != nil {
		return doc, nil, err
	}
	if doc.Version != viewpkg.Version {
		return doc, nil, fmt.Errorf("unsupported ViewDoc version %d (this CLI understands version %d)", doc.Version, viewpkg.Version)
	}
	return doc, raw, nil
}

type healthResult struct {
	Status        string   `json:"status"`
	Version       int      `json:"version"`
	UptimeMs      int64    `json:"uptimeMs"`
	SchemaVersion int      `json:"schemaVersion"`
	Harnesses     []string `json:"harnesses"`
}
