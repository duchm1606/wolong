package devin

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/duchoang/wolong/internal/harness"
)

// usageFigures is one sanitized usage report. Invalid negative or non-finite
// figures are dropped rather than propagated.
type usageFigures struct {
	reported              bool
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

func tokenField(obj map[string]any, keys ...string) (int64, bool) {
	for _, k := range keys {
		v, ok := obj[k]
		if !ok || v == nil {
			continue
		}
		f, valid := number(v)
		if !valid || math.Trunc(f) != f || f > float64(math.MaxInt64) {
			return 0, true
		}
		return int64(f), true
	}
	return 0, false
}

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
	inputKeys      = []string{"inputTokens", "input_tokens"}
	outputKeys     = []string{"outputTokens", "output_tokens"}
	cacheReadKeys  = []string{"cachedTokens", "cacheReadTokens", "cachedReadTokens", "cache_read_input_tokens", "cacheReadInputTokens", "cached_read_input_tokens", "cachedReadInputTokens", "cached_input_tokens", "cachedInputTokens"}
	cacheWriteKeys = []string{"cacheWriteTokens", "cachedWriteTokens", "cache_creation_input_tokens", "cacheCreationInputTokens", "cache_write_input_tokens", "cacheWriteInputTokens"}
	costKeys       = []string{"costUsd", "cost_usd", "total_cost_usd", "costUSD"}
)

func figures(obj map[string]any) usageFigures {
	var f usageFigures
	if v, ok := tokenField(obj, inputKeys...); ok {
		f.reported, f.input = true, v
	}
	if v, ok := tokenField(obj, outputKeys...); ok {
		f.reported, f.output = true, v
	}
	if v, ok := tokenField(obj, cacheReadKeys...); ok {
		f.reported, f.cacheRead = true, v
	}
	if v, ok := tokenField(obj, cacheWriteKeys...); ok {
		f.reported, f.cacheWrite = true, v
	}
	if c, present := costField(obj, costKeys...); present {
		f.reported = true
		f.cost = c
	}
	f.model = stringField(obj, "model")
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
		if f.cost == nil {
			if c, present := acpCostObject(parent); present {
				f.reported = true
				if c != nil {
					v := *c
					f.cost = &v
				}
			}
		}
		if f.model == "" {
			f.model = stringField(parent, "model")
		}
	}
}

// acpCostObject reads the standardized usage_update cost shape. Only USD can
// fill CostUSD; another currency is still a usage report, but its amount is not
// pretend dollars.
func acpCostObject(obj map[string]any) (*float64, bool) {
	cost, ok := asMap(obj["cost"])
	if !ok {
		return nil, false
	}
	amount, valid := number(cost["amount"])
	currency := stringField(cost, "currency")
	if !valid || (currency != "" && !strings.EqualFold(currency, "USD")) {
		return nil, true
	}
	return &amount, true
}

func addUsage(dst *usageFigures, src usageFigures) {
	if !src.reported {
		return
	}
	dst.reported = true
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

type acpUsage struct {
	figures  usageFigures
	snapshot bool
}

func nested(obj map[string]any, keys ...string) (map[string]any, bool) {
	for _, k := range keys {
		if m, ok := asMap(obj[k]); ok {
			return m, true
		}
	}
	return nil, false
}

func directUsageObject(obj map[string]any) (map[string]any, bool) {
	return nested(obj, "usage", "tokenUsage", "token_usage")
}

func hasUsageSignal(obj map[string]any) bool {
	keys := [][]string{inputKeys, outputKeys, cacheReadKeys, cacheWriteKeys, costKeys}
	for _, group := range keys {
		for _, k := range group {
			if _, ok := obj[k]; ok {
				return true
			}
		}
	}
	_, ok := obj["cost"]
	return ok
}

// makeACPUsage reads one explicit object. A tokenUsage object with a total is
// a cumulative snapshot; a flat object (or its last) is one delta the session
// accumulates. The final prompt result is authoritative regardless.
func makeACPUsage(obj map[string]any, parents ...map[string]any) acpUsage {
	target := obj
	snapshot := false
	if total, ok := nested(obj, "total", "totalTokenUsage", "total_token_usage"); ok {
		target, snapshot = total, true
	} else if last, ok := nested(obj, "last", "lastTokenUsage", "last_token_usage"); ok {
		target = last
	}
	f := figures(target)
	f.reported = true // an explicit usage/tokenUsage key is a report even if a figure is absent
	mergeUsage(&f, append([]map[string]any{target, obj}, parents...)...)
	return acpUsage{figures: f, snapshot: snapshot}
}

func findACPUsage(obj map[string]any) (acpUsage, bool) {
	if u, ok := directUsageObject(obj); ok {
		return makeACPUsage(u, obj), true
	}
	if update, ok := nested(obj, "update"); ok {
		if u, ok := directUsageObject(update); ok {
			return makeACPUsage(u, update, obj), true
		}
		if hasUsageSignal(update) {
			return makeACPUsage(update, update, obj), true
		}
	}
	if hasUsageSignal(obj) {
		return makeACPUsage(obj, obj), true
	}
	return acpUsage{}, false
}

func parseACPUsage(raw json.RawMessage) (acpUsage, bool) {
	obj, ok := decodeObject(string(raw))
	if !ok {
		return acpUsage{}, false
	}
	return findACPUsage(obj)
}

// observeUsageUpdate folds one session/update usage payload into the session's
// accumulated usage. Flat payloads are deltas; an explicit total is a snapshot.
func (s *Session) observeUsageUpdate(params json.RawMessage) {
	u, ok := parseACPUsage(params)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if u.snapshot {
		s.usageUpdates = u.figures
	} else {
		addUsage(&s.usageUpdates, u.figures)
	}
}

// observeFinalUsage records the usage of the completed prompt turn. When the
// final result says anything about usage it replaces the accumulated updates,
// which may only have been partial progress figures.
func (s *Session) observeFinalUsage(result json.RawMessage) {
	u, ok := parseACPUsage(result)
	if !ok {
		return
	}
	s.mu.Lock()
	s.usageFinal = u.figures
	s.usageFinalSet = true
	s.mu.Unlock()
}

// Usage implements harness.UsageReporter.
func (s *Session) Usage() harness.Usage {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.usageUpdates
	if s.usageFinalSet {
		f = s.usageFinal
	}
	return f.usage()
}
