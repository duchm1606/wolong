package devin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// maxLine bounds one JSON-RPC line from the agent.
const maxLine = 8 << 20

// JSON-RPC 2.0 error codes used when answering the agent.
const (
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// rpcError is a JSON-RPC error object.
type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message) }

// envelope is any JSON-RPC 2.0 message.
type envelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type response struct {
	result json.RawMessage
	err    error
}

// handler answers the agent's requests and consumes its notifications.
type handler interface {
	// request returns the result to send back, or an *rpcError.
	request(method string, params json.RawMessage) (any, error)
	notify(method string, params json.RawMessage)
	// junk receives a stdout line that was not valid JSON-RPC.
	junk(line []byte)
}

// conn is a bidirectional JSON-RPC 2.0 connection over a reader and a writer.
type conn struct {
	w  io.Writer
	wm sync.Mutex

	mu       sync.Mutex
	next     int64
	pending  map[int64]chan response
	closed   bool
	closeErr error

	h    handler
	done chan struct{} // closed when the read loop ends
}

func newConn(r io.Reader, w io.Writer, h handler) *conn {
	c := &conn{w: w, pending: map[int64]chan response{}, h: h, done: make(chan struct{})}
	go c.readLoop(r)
	return c
}

func (c *conn) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.wm.Lock()
	defer c.wm.Unlock()
	_, err = c.w.Write(append(b, '\n'))
	return err
}

// pendingCall is a request that has been written and not yet answered.
type pendingCall struct {
	c      *conn
	id     int64
	method string
	ch     chan response
}

// start writes a request and returns without waiting for its answer, so the
// caller knows the request is on the wire before it does anything else.
func (c *conn) start(method string, params any) (*pendingCall, error) {
	ch := make(chan response, 1)
	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		return nil, err
	}
	c.next++
	id := c.next
	c.pending[id] = ch
	c.mu.Unlock()
	p := &pendingCall{c: c, id: id, method: method, ch: ch}
	if err := c.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		p.drop()
		return nil, fmt.Errorf("send %s: %w", method, err)
	}
	return p, nil
}

func (p *pendingCall) drop() {
	p.c.mu.Lock()
	delete(p.c.pending, p.id)
	p.c.mu.Unlock()
}

// wait blocks for the response, ctx, or the connection ending.
func (p *pendingCall) wait(ctx context.Context) (json.RawMessage, error) {
	select {
	case r := <-p.ch:
		if r.err != nil {
			return nil, fmt.Errorf("%s: %w", p.method, r.err)
		}
		return r.result, nil
	case <-ctx.Done():
		p.drop()
		return nil, ctx.Err()
	}
}

// call sends a request and waits for its response.
func (c *conn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p, err := c.start(method, params)
	if err != nil {
		return nil, err
	}
	return p.wait(ctx)
}

// notify sends a notification (a request without an id).
func (c *conn) notify(method string, params any) error {
	return c.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *conn) fail(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed, c.closeErr = true, err
	pending := c.pending
	c.pending = map[int64]chan response{}
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- response{err: err}
	}
}

var errAgentGone = errors.New("agent closed its output before answering")

func (c *conn) readLoop(r io.Reader) {
	defer close(c.done)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var m envelope
		if err := json.Unmarshal(line, &m); err != nil || m.JSONRPC != "2.0" {
			c.h.junk(append([]byte(nil), line...))
			continue
		}
		hasID := len(m.ID) > 0 && string(m.ID) != "null"
		switch {
		case m.Method != "" && hasID:
			go c.serve(m)
		case m.Method != "":
			c.h.notify(m.Method, m.Params)
		case hasID:
			c.deliver(m)
		default:
			c.h.junk(append([]byte(nil), line...))
		}
	}
	if err := sc.Err(); err != nil {
		c.fail(fmt.Errorf("reading agent output: %w", err))
		return
	}
	c.fail(errAgentGone)
}

// deliver completes the pending call a response answers. A response whose id
// is unknown (or not ours) is dropped.
func (c *conn) deliver(m envelope) {
	var id int64
	if err := json.Unmarshal(m.ID, &id); err != nil {
		return
	}
	c.mu.Lock()
	ch, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if !ok {
		return
	}
	if m.Error != nil {
		ch <- response{err: m.Error}
		return
	}
	ch <- response{result: m.Result}
}

// serve answers one request from the agent.
func (c *conn) serve(m envelope) {
	result, err := c.h.request(m.Method, m.Params)
	reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if err != nil {
		var re *rpcError
		if !errors.As(err, &re) {
			re = &rpcError{Code: -32603, Message: err.Error()}
		}
		reply["error"] = re
	} else {
		reply["result"] = result
	}
	_ = c.write(reply)
}
