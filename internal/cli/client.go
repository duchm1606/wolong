package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/contract"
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

type apiStatusError struct {
	status int
	msg    string
}

func (e *apiStatusError) Error() string { return e.msg }

func responseError(status int, raw []byte) error {
	var er remoteErrorBody
	if err := json.Unmarshal(raw, &er); err == nil && er.Error.Message != "" {
		if er.Error.Kind != "" && er.Error.Code != "" {
			return &apiStatusError{status: status, msg: fmt.Sprintf("%s %s: %s", printable(er.Error.Kind), printable(er.Error.Code), printable(er.Error.Message))}
		}
		return &apiStatusError{status: status, msg: fmt.Sprintf("HTTP %d: %s", status, printable(er.Error.Message))}
	}
	text := printable(strings.TrimSpace(string(raw)))
	if len(text) > 240 {
		text = text[:240] + "..."
	}
	if text == "" {
		return &apiStatusError{status: status, msg: fmt.Sprintf("HTTP %d", status)}
	}
	return &apiStatusError{status: status, msg: fmt.Sprintf("HTTP %d: %s", status, text)}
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

func (c *apiClient) fetchStats(ctx context.Context, q contract.StatsQuery) (contract.StatsResponse, []byte, error) {
	var stats contract.StatsResponse
	path := "/v1/stats"
	values := url.Values{}
	if q.ProjectID != "" {
		values.Set("project", q.ProjectID)
	}
	if q.Since != 0 {
		values.Set("since", fmt.Sprint(q.Since))
	}
	if q.Until != 0 {
		values.Set("until", fmt.Sprint(q.Until))
	}
	if len(values) > 0 {
		path += "?" + values.Encode()
	}
	raw, err := c.getJSON(ctx, path, &stats)
	if err != nil {
		return stats, nil, err
	}
	return stats, raw, nil
}

func (c *apiClient) fetchSeats(ctx context.Context, q contract.SeatsQuery) (contract.SeatsResponse, []byte, error) {
	var seats contract.SeatsResponse
	values := url.Values{}
	for name, v := range map[string]string{"project": q.ProjectID, "host": q.HostID, "task": q.TaskID, "state": q.State, "cursor": q.Cursor} {
		if v != "" {
			values.Set(name, v)
		}
	}
	if q.Since != 0 {
		values.Set("since", fmt.Sprint(q.Since))
	}
	if q.Limit != 0 {
		values.Set("limit", fmt.Sprint(q.Limit))
	}
	path := "/v1/seats"
	if len(values) > 0 {
		path += "?" + values.Encode()
	}
	raw, err := c.getJSON(ctx, path, &seats)
	if err != nil {
		return seats, nil, err
	}
	return seats, raw, nil
}

func (c *apiClient) putJSON(ctx context.Context, path string, body, out any) error {
	status, raw, err := c.do(ctx, http.MethodPut, path, body)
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

func (c *apiClient) fetchTail(ctx context.Context, taskID, seat string, afterSeq int64) (viewpkg.TailView, []byte, error) {
	var tail viewpkg.TailView
	path := "/v1/tasks/" + url.PathEscape(taskID) + "/tail"
	q := url.Values{}
	if seat != "" {
		q.Set("seat", seat)
	}
	if afterSeq > 0 {
		q.Set("afterSeq", fmt.Sprint(afterSeq))
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	raw, err := c.getJSON(ctx, path, &tail)
	if err != nil {
		return tail, nil, err
	}
	if tail.Version != viewpkg.TailVersion {
		return tail, nil, fmt.Errorf("unsupported TailView version %d (this CLI understands version %d)", tail.Version, viewpkg.TailVersion)
	}
	return tail, raw, nil
}

func configEndpoint(resource contract.ConfigResource, key string) (string, error) {
	if !resource.Valid() {
		return "", fmt.Errorf("unknown config resource %q", resource)
	}
	path := "/v1/config/" + url.PathEscape(string(resource))
	if key != "" {
		path += "/" + url.PathEscape(key)
	}
	return path, nil
}

func (c *apiClient) fetchConfig(ctx context.Context, resource contract.ConfigResource, key string) (contract.ConfigGetResponse, error) {
	var res contract.ConfigGetResponse
	path, err := configEndpoint(resource, key)
	if err != nil {
		return res, err
	}
	if _, err := c.getJSON(ctx, path, &res); err != nil {
		return res, err
	}
	if res.Version != contract.ConfigVersion {
		return res, fmt.Errorf("unsupported Config API version %d (this CLI understands version %d)", res.Version, contract.ConfigVersion)
	}
	return res, nil
}

func (c *apiClient) listConnectionConfigs(ctx context.Context) (configListResponse, error) {
	var res configListResponse
	if _, err := c.getJSON(ctx, "/v1/config/connections", &res); err != nil {
		return res, err
	}
	if res.Version != contract.ConfigVersion {
		return res, fmt.Errorf("unsupported Config API version %d (this CLI understands version %d)", res.Version, contract.ConfigVersion)
	}
	return res, nil
}

func (c *apiClient) putConfig(ctx context.Context, resource contract.ConfigResource, key string, req contract.ConfigPutRequest) (contract.ConfigPutResponse, error) {
	var res contract.ConfigPutResponse
	path, err := configEndpoint(resource, key)
	if err != nil {
		return res, err
	}
	if err := c.putJSON(ctx, path, req, &res); err != nil {
		return res, err
	}
	if res.Version != contract.ConfigVersion {
		return res, fmt.Errorf("unsupported Config API version %d (this CLI understands version %d)", res.Version, contract.ConfigVersion)
	}
	return res, nil
}

type sseEvent struct {
	Event string
	Data  string
	ID    string
}

// streamSSE reads one SSE stream until the server ends it, the handler fails,
// or ctx is cancelled. It deliberately uses a client without an overall
// timeout: view invalidation streams are long-lived by design.
func (c *apiClient) streamSSE(ctx context.Context, path string, handle func(sseEvent) error) error {
	return c.streamSSEHeaders(ctx, path, nil, handle)
}

func (c *apiClient) streamSSEHeaders(ctx context.Context, path string, headers map[string]string, handle func(sseEvent) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if readErr != nil {
			return readErr
		}
		return responseError(resp.StatusCode, raw)
	}

	br := bufio.NewReader(resp.Body)
	eventName, id := "", ""
	var data strings.Builder
	dataSeen := false
	dispatch := func() error {
		if eventName == "" && id == "" && !dataSeen {
			return nil
		}
		ev := sseEvent{Event: eventName, Data: data.String(), ID: id}
		if ev.Event == "" {
			ev.Event = "message"
		}
		eventName, id = "", ""
		data.Reset()
		dataSeen = false
		return handle(ev)
	}
	for {
		line, readErr := br.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			if line == "" {
				if err := dispatch(); err != nil {
					return err
				}
			} else if !strings.HasPrefix(line, ":") {
				field, value, hasColon := strings.Cut(line, ":")
				if !hasColon {
					value = ""
				}
				value = strings.TrimPrefix(value, " ")
				switch field {
				case "event":
					eventName = value
				case "data":
					if dataSeen {
						data.WriteByte('\n')
					}
					data.WriteString(value)
					dataSeen = true
				case "id":
					id = value
				}
			}
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			if err := dispatch(); err != nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(readErr, io.EOF) {
			return fmt.Errorf("%s stream ended", path)
		}
		return readErr
	}
}

func (c *apiClient) streamViewEvents(ctx context.Context, handle func(viewpkg.ViewChangedEvent) error) error {
	return c.streamViewEventsSince(ctx, "", handle)
}

func (c *apiClient) streamViewEventsSince(ctx context.Context, knownEtag string, handle func(viewpkg.ViewChangedEvent) error) error {
	headers := map[string]string{}
	if knownEtag != "" {
		headers["If-None-Match"] = knownEtag
	}
	return c.streamSSEHeaders(ctx, "/v1/view/events", headers, func(ev sseEvent) error {
		if ev.Event != viewpkg.EventViewChanged {
			return nil
		}
		var change viewpkg.ViewChangedEvent
		if err := json.Unmarshal([]byte(ev.Data), &change); err != nil {
			return fmt.Errorf("decode view_changed event: %w", err)
		}
		return handle(change)
	})
}

type healthResult struct {
	Status        string   `json:"status"`
	Version       int      `json:"version"`
	UptimeMs      int64    `json:"uptimeMs"`
	SchemaVersion int      `json:"schemaVersion"`
	Harnesses     []string `json:"harnesses"`
}
