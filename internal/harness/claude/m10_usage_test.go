package claude_test

import "testing"

// A modelUsage entry whose costBasis is "unknown" means the harness does not
// know the price: the tokens are kept, the run stays unpriced, even when it also
// printed a total cost.
func TestUnknownCostBasisLeavesTheRunUnpriced(t *testing.T) {
	bin := claudeScript(t, `{"type":"result","subtype":"success","result":"VERDICT: CLEAN","total_cost_usd":0.5,"usage":{"input_tokens":2,"output_tokens":17},"modelUsage":{"m-priced":{"inputTokens":1,"outputTokens":7,"costUSD":0.25},"m-custom":{"inputTokens":1,"outputTokens":10,"costUSD":0.25,"costBasis":"unknown"}}}`)
	seat := launchScriptedClaude(t, bin)
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 2 || u.OutputTokens != 17 {
		t.Fatalf("tokens were not kept: %+v", u)
	}
	if u.CostUSD != nil {
		t.Fatalf("a cost of unknown basis became a price: %v", *u.CostUSD)
	}
}
