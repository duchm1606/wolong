package claude

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/duchoang/wolong/internal/harness"
)

// usageFigures is one sanitized usage object as a harness reported it. Token
// keys that were present but invalid count as "reported" (the object was there)
// but contribute no figure.
type usageFigures struct {
	reported bool
	// unpriced is set when the harness said it does not know the price of some
	// of the usage (a modelUsage entry whose costBasis is "unknown"): any cost it
	// also printed is then not a price, and the run is left unpriced.
	unpriced              bool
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
	inputKeys      = []string{"input_tokens", "inputTokens"}
	outputKeys     = []string{"output_tokens", "outputTokens"}
	cacheReadKeys  = []string{"cache_read_input_tokens", "cacheReadInputTokens", "cacheReadTokens", "cachedReadTokens", "cachedTokens", "cached_input_tokens", "cachedInputTokens"}
	cacheWriteKeys = []string{"cache_creation_input_tokens", "cacheCreationInputTokens", "cacheWriteTokens", "cachedWriteTokens", "cache_write_input_tokens", "cacheWriteInputTokens"}
	costKeys       = []string{"total_cost_usd", "costUSD", "costUsd", "cost_usd"}
)

// figures reads the token and cost spellings Claude or its modelUsage object
// uses. present cost/token keys make the object reported even when their values
// are invalid; invalid values themselves are dropped.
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
	f.model = stringField(obj, "model", "canonicalModel")
	return f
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

func mergeUsage(dst *usageFigures, parent map[string]any) {
	if dst.cost == nil {
		if c, _ := costField(parent, costKeys...); c != nil {
			v := *c
			dst.cost = &v
		}
	}
	if _, present := costField(parent, costKeys...); present {
		dst.reported = true
	}
	if dst.model == "" {
		dst.model = stringField(parent, "model", "canonicalModel")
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

type claudeOutput struct {
	structured bool
	result     string
	hasResult  bool
	assistant  []string
	usage      usageFigures
	hasUsage   bool
	fallback   usageFigures
	model      string
}

func claudeEvent(m map[string]any) bool {
	switch stringField(m, "type") {
	case "system", "user", "assistant", "result", "command_lifecycle", "control_response", "rate_limit_event":
		return true
	}
	_, hasResult := m["result"]
	_, hasUsage := m["usage"]
	_, hasCost := m["total_cost_usd"]
	return hasResult && (hasUsage || hasCost)
}

func contentText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	list, ok := v.([]any)
	if !ok {
		return ""
	}
	var b strings.Builder
	for _, item := range list {
		block, ok := asMap(item)
		if !ok {
			continue
		}
		if stringField(block, "type") == "text" {
			if s, ok := block["text"].(string); ok {
				b.WriteString(s)
			}
		}
	}
	return b.String()
}

func modelUsage(m map[string]any) usageFigures {
	mm, ok := asMap(m["modelUsage"])
	if !ok || len(mm) == 0 {
		return usageFigures{}
	}
	keys := make([]string, 0, len(mm))
	for k := range mm {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out usageFigures
	var costSum float64
	allCosts := true
	for _, k := range keys {
		one, ok := asMap(mm[k])
		if !ok {
			continue
		}
		f := figures(one)
		if strings.EqualFold(strings.TrimSpace(stringField(one, "costBasis", "cost_basis")), "unknown") {
			out.unpriced = true
		}
		out.input += f.input
		out.output += f.output
		out.cacheRead += f.cacheRead
		out.cacheWrite += f.cacheWrite
		out.reported = true
		if f.cost != nil {
			costSum += *f.cost
		} else {
			allCosts = false
		}
		if out.model == "" {
			out.model = f.model
		}
		if out.model == "" {
			out.model = k
		}
	}
	if allCosts && len(keys) > 0 && !out.unpriced {
		out.cost = &costSum
	}
	return out
}

func processClaudeEvent(m map[string]any, out *claudeOutput) {
	typ := stringField(m, "type")
	if typ == "system" && out.model == "" {
		out.model = stringField(m, "model")
	}
	switch typ {
	case "assistant":
		msg, ok := asMap(m["message"])
		if !ok {
			return
		}
		if parent, _ := m["parent_tool_use_id"].(string); parent != "" {
			return
		}
		if text := contentText(msg["content"]); text != "" {
			out.assistant = append(out.assistant, text)
		}
		if out.model == "" {
			out.model = stringField(msg, "model")
		}
		if um, ok := asMap(msg["usage"]); ok {
			f := figures(um)
			if f.model == "" {
				f.model = stringField(msg, "model")
			}
			addUsage(&out.fallback, f)
		}
	case "result":
		if s, ok := m["result"].(string); ok {
			out.result, out.hasResult = s, true
		}
		byModel := modelUsage(m)
		if um, ok := asMap(m["usage"]); ok {
			f := figures(um)
			f.reported = true // the result's usage object is a report even if a field is absent
			mergeUsage(&f, m)
			if f.cost == nil {
				f.cost = byModel.cost
			}
			if f.model == "" {
				f.model = byModel.model
			}
			out.usage, out.hasUsage = f, true
		} else if f := byModel; f.reported {
			mergeUsage(&f, m)
			out.usage, out.hasUsage = f, true
		} else {
			var f usageFigures
			mergeUsage(&f, m)
			if f.reported {
				out.usage, out.hasUsage = f, true
			}
		}
		if out.model == "" {
			out.model = stringField(m, "model")
		}
		if byModel.unpriced && out.hasUsage {
			// The tokens stand; a price the harness says it does not know is no price.
			out.usage.cost, out.usage.unpriced = nil, true
		}
	}
}

func parseClaudeOutput(raw string) claudeOutput {
	var out claudeOutput
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		m, ok := decodeObject(line)
		if !ok || !claudeEvent(m) {
			continue
		}
		out.structured = true
		processClaudeEvent(m, &out)
	}
	if !out.structured {
		if m, ok := decodeObject(strings.TrimSpace(raw)); ok && claudeEvent(m) {
			out.structured = true
			processClaudeEvent(m, &out)
		}
	}
	if !out.hasUsage && out.fallback.reported {
		out.usage, out.hasUsage = out.fallback, true
	}
	if out.usage.model == "" {
		out.usage.model = out.model
	}
	return out
}

// claudeText is the plain-text form of a stream-json or json Claude result.
// Output that is not one of those formats is already plain text and is passed
// through byte for byte (a legacy fake, stderr of a failed start, and so on).
func claudeText(raw string) string {
	parsed := parseClaudeOutput(raw)
	if !parsed.structured {
		return raw
	}
	if parsed.hasResult {
		return parsed.result
	}
	return strings.Join(parsed.assistant, "\n")
}

func claudeUsage(raw string) harness.Usage {
	parsed := parseClaudeOutput(raw)
	if !parsed.structured || !parsed.hasUsage {
		return harness.Usage{Reported: false}
	}
	return parsed.usage.usage()
}
