package redact

import (
	"strings"
	"testing"
)

func TestSecretsAreMasked(t *testing.T) {
	for _, in := range []string{
		"export API_KEY=sk-live-secret && make test",
		`{"command":"curl -H 'Authorization: Bearer abcdefgh12345678' x"}`,
		`password: "hunter2"`,
		"GITHUB_TOKEN='abc123'",
		"using key sk-proj-ABCDEFGHIJKLMNOPQRSTUV",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----",
	} {
		out := Secrets(in)
		for _, leak := range []string{"sk-live-secret", "abcdefgh12345678", "hunter2", "abc123", "ABCDEFGHIJKLMNOPQRSTUV", "MIIEow"} {
			if strings.Contains(out, leak) {
				t.Fatalf("%q -> %q still holds %q", in, out, leak)
			}
		}
		if !strings.Contains(out, Marker) {
			t.Fatalf("%q -> %q: nothing marked", in, out)
		}
	}
	for _, keep := range []string{"builder: committed danger.txt", "VERDICT: CLEAN", "task accepted at commit 1234567890ab", "reviewer: read the diff"} {
		if got := Secrets(keep); got != keep {
			t.Fatalf("%q changed to %q", keep, got)
		}
	}
}
