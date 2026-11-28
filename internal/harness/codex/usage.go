package codex

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/duchoang/wolong/internal/harness"
)

// usageFigures is one sanitized usage object as the harness reported it.
// invalid is set when a token figure was present but not a valid count (negative,
// fractional, out of range, not a number): the object then cannot be summed
// without inventing a figure, so the whole report is unavailable (never a 0).
type usageFigures struct {
	reported              bool
	invalid               bool
	input, output         int64
	cacheRead, cacheWrite int64
	cost                  *float64
	model                 string
}

func decodeObject(s string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, false
	}
	return m, true
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func number(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case json.Number:
		var err error
		f, err = strconv.ParseFloat(n.String(), 64)
		if err != nil {
			return 0, false
		}
	case float64:
		f = n
	case int64:
		f = float64(n)
	case int:
		f = float64(n)
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return f, true
}

func tokenField(obj map[string]any, keys ...string) (int64, error) {
	for _, k := range keys {
		v, ok := obj[k]
		if !ok || v == nil {
			continue
		}
		f, valid := number(v)
		if !valid || math.Trunc(f) != f || f > float64(math.MaxInt64) {
			return 0, errInvalidFigure
		}
		return int64(f), nil
	}
	return 0, errAbsentFigure
}

// Why tokenField has no figure.
var (
	errAbsentFigure  = errors.New("absent")
	errInvalidFigure = errors.New("invalid")
)

func costField(obj map[string]any, keys ...string) (*float64, bool) {
	for _, k := range keys {
		v, ok := obj[k]
		if !ok || v == nil {
			continue
		}
		f, valid := number(v)
		if !valid {
			return nil, true
		}
		return &f, true
	}
	return nil, false
}

func stringField(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := obj[k].(string); ok {
			return s
		}
	}
	return ""
}

var (
	inputKeys      = []string{"input_tokens", "inputTokens"}
	outputKeys     = []string{"output_tokens", "outputTokens"}
	cacheReadKeys  = []string{"cached_input_tokens", "cachedInputTokens", "cache_read_input_tokens", "cacheReadInputTokens", "cacheReadTokens", "cachedReadTokens", "cachedTokens"}
	cacheWriteKeys = []string{"cache_write_input_tokens", "cacheWriteInputTokens", "cache_creation_input_tokens", "cacheCreationInputTokens", "cacheWriteTokens", "cachedWriteTokens"}
	costKeys       = []string{"cost_usd", "costUSD", "costUsd", "total_cost_usd"}
)

func figures(obj map[string]any) usageFigures {
	var f usageFigures
	for _, fig := range []struct {
		keys []string
		dst  *int64
	}{{inputKeys, &f.input}, {outputKeys, &f.output}, {cacheReadKeys, &f.cacheRead}, {cacheWriteKeys, &f.cacheWrite}} {
		switch v, err := tokenField(obj, fig.keys...); err {
		case nil:
			f.reported, *fig.dst = true, v
		case errInvalidFigure:
			f.reported, f.invalid = true, true
		}
	}
	if c, present := costField(obj, costKeys...); present {
		f.reported = true
		f.cost = c
	}
	f.model = stringField(obj, "model", "canonicalModel")
	return f
}

func mergeUsage(f *usageFigures, parents ...map[string]any) {
	for _, parent := range parents {
		if parent == nil {
			continue
		}
		if f.cost == nil {
			if c, _ := costField(parent, costKeys...); c != nil {
				v := *c
				f.cost = &v
			}
		}
		if _, present := costField(parent, costKeys...); present {
			f.reported = true
		}
		if f.model == "" {
			f.model = stringField(parent, "model", "canonicalModel")
		}
	}
}

func addUsage(dst *usageFigures, src usageFigures) {
	if !src.reported {
		return
	}
	dst.reported = true
	dst.invalid = dst.invalid || src.invalid
	dst.input += src.input
	dst.output += src.output
	dst.cacheRead += src.cacheRead
	dst.cacheWrite += src.cacheWrite
	if src.cost != nil {
		c := *src.cost
		dst.cost = &c
	}
	if src.model != "" {
		dst.model = src.model
	}
}

func (f usageFigures) usage() harness.Usage {
	if f.invalid {
		return harness.Usage{Reported: false, Model: f.model}
	}
	u := harness.Usage{
		Reported:         f.reported,
		InputTokens:      f.input,
		OutputTokens:     f.output,
		CacheReadTokens:  f.cacheRead,
		CacheWriteTokens: f.cacheWrite,
		Model:            f.model,
	}
	if f.cost != nil {
		c := *f.cost
		u.CostUSD = &c
	}
	return u
}

func explicitUsage(obj map[string]any, parents ...map[string]any) usageFigures {
	f := figures(obj)
	f.reported = true // an explicit usage object is a report even when a figure is absent
	mergeUsage(&f, append([]map[string]any{obj}, parents...)...)
	return f
}

type codexOutput struct {
	structured       bool
	final            usageFigures
	hasFinal         bool
	snapshot         usageFigures
	hasSnapshot      bool
	deltas           usageFigures
	lastAgentMessage string
	hasAgentMessage  bool
	model            string
}

func knownCodexEvent(typ, method string) bool {
	switch typ {
	case "thread.started", "turn.started", "turn.completed", "turn.failed", "item.started", "item.updated", "item.completed", "error", "token_count", "token_usage_record", "usage", "thread.tokenUsage.updated":
		return true
	}
	switch method {
	case "turn/completed", "turn.completed", "thread/tokenUsage/updated", "thread.tokenUsage.updated", "thread/started", "item/completed", "item/updated":
		return true
	}
	return false
}

func nested(obj map[string]any, keys ...string) (map[string]any, bool) {
	for _, k := range keys {
		if m, ok := asMap(obj[k]); ok {
			return m, true
		}
	}
	return nil, false
}

func agentMessageText(item map[string]any) (string, bool) {
	typ := strings.ToLower(strings.ReplaceAll(stringField(item, "type", "item_type", "itemType"), "_", ""))
	if typ != "agentmessage" && typ != "assistantmessage" {
		return "", false
	}
	s, ok := item["text"].(string)
	return s, ok
}

func applyTokenUsage(tu, parent map[string]any, out *codexOutput) {
	if total, ok := nested(tu, "total", "total_token_usage", "totalTokenUsage"); ok {
		out.snapshot = explicitUsage(total, tu, parent)
		out.hasSnapshot = true
		return
	}
	if last, ok := nested(tu, "last", "last_token_usage", "lastTokenUsage"); ok {
		addUsage(&out.deltas, explicitUsage(last, tu, parent))
		return
	}
	out.snapshot = explicitUsage(tu, parent)
	out.hasSnapshot = true
}

func noteModel(m map[string]any, out *codexOutput) {
	if out.model == "" {
		out.model = stringField(m, "model")
	}
	params, _ := asMap(m["params"])
	for _, container := range []map[string]any{m, params} {
		if container == nil || out.model != "" {
			continue
		}
		if thread, ok := nested(container, "thread"); ok {
			out.model = stringField(thread, "model")
		}
	}
}

func processCodexEvent(m map[string]any, out *codexOutput) {
	typ := stringField(m, "type")
	method := stringField(m, "method")
	params, _ := asMap(m["params"])
	noteModel(m, out)

	var item map[string]any
	if typ == "item.completed" || typ == "item.updated" {
		item, _ = asMap(m["item"])
	}
	if (method == "item/completed" || method == "item/updated") && params != nil {
		item, _ = asMap(params["item"])
	}
	if item != nil {
		if text, ok := agentMessageText(item); ok {
			out.lastAgentMessage, out.hasAgentMessage = text, true
		}
	}

	switch {
	case typ == "turn.completed" || method == "turn/completed" || method == "turn.completed":
		if um, ok := asMap(m["usage"]); ok {
			out.final = explicitUsage(um, m)
			out.hasFinal = true
			return
		}
		if params != nil {
			if um, ok := asMap(params["usage"]); ok {
				out.final = explicitUsage(um, params, m)
				out.hasFinal = true
				return
			}
			if turn, ok := nested(params, "turn"); ok {
				if um, ok := asMap(turn["usage"]); ok {
					out.final = explicitUsage(um, turn, params, m)
					out.hasFinal = true
					return
				}
			}
		}
	case method == "thread/tokenUsage/updated" || typ == "thread.tokenUsage.updated":
		if params != nil {
			if tu, ok := nested(params, "tokenUsage", "token_usage"); ok {
				applyTokenUsage(tu, params, out)
			}
		}
	case typ == "token_count":
		if info, ok := nested(m, "info"); ok {
			if total, ok := nested(info, "total_token_usage", "totalTokenUsage", "total"); ok {
				out.snapshot = explicitUsage(total, info, m)
				out.hasSnapshot = true
			}
			if last, ok := nested(info, "last_token_usage", "lastTokenUsage", "last"); ok {
				addUsage(&out.deltas, explicitUsage(last, info, m))
			}
		}
	case typ == "token_usage_record":
		if payload, ok := nested(m, "payload"); ok {
			if total, ok := nested(payload, "thread_token_usage", "threadTokenUsage", "total_token_usage", "totalTokenUsage"); ok {
				out.snapshot = explicitUsage(total, payload, m)
				out.hasSnapshot = true
			} else if turn, ok := nested(payload, "turn_token_usage", "turnTokenUsage"); ok {
				out.snapshot = explicitUsage(turn, payload, m)
				out.hasSnapshot = true
			} else if u, ok := nested(payload, "usage"); ok {
				addUsage(&out.deltas, explicitUsage(u, payload, m))
			}
		}
	default:
		if um, ok := asMap(m["usage"]); ok {
			out.snapshot = explicitUsage(um, m)
			out.hasSnapshot = true
		} else if tu, ok := nested(m, "tokenUsage", "token_usage"); ok {
			applyTokenUsage(tu, m, out)
		}
	}
}

func parseCodexOutput(raw string) codexOutput {
	var out codexOutput
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		m, ok := decodeObject(line)
		if !ok {
			continue
		}
		typ, method := stringField(m, "type"), stringField(m, "method")
		if !knownCodexEvent(typ, method) {
			continue
		}
		out.structured = true
		processCodexEvent(m, &out)
	}
	for _, f := range []*usageFigures{&out.final, &out.snapshot, &out.deltas} {
		if f.model == "" {
			f.model = out.model
		}
	}
	return out
}

func (p codexOutput) usage() harness.Usage {
	switch {
	case p.hasFinal:
		return p.final.usage()
	case p.hasSnapshot:
		return p.snapshot.usage()
	case p.deltas.reported:
		return p.deltas.usage()
	default:
		return harness.Usage{Reported: false}
	}
}

func codexUsage(raw string) harness.Usage { return parseCodexOutput(raw).usage() }

// codexAgentText is the newest agent message in a JSONL event stream. ok is
// false when the stream has no agent message (or is not a Codex event stream).
func codexAgentText(raw string) (text string, ok bool) {
	parsed := parseCodexOutput(raw)
	return parsed.lastAgentMessage, parsed.hasAgentMessage
}
