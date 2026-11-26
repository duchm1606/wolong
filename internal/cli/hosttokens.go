package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// hostTokenFlag is the repeatable `--host-token <hostId>=<token>` flag of
// `wolong serve`: the credential of one remote host. Both halves are required, a
// host is listed once, and no credential serves two hosts: a host that is
// compromised must not be able to speak for another.
type hostTokenFlag map[string]string // hostId -> token

func (f *hostTokenFlag) String() string {
	if f == nil {
		return ""
	}
	ids := make([]string, 0, len(*f))
	for id := range *f {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return strings.Join(ids, ",") // host ids only: the tokens are secrets
}

func (f *hostTokenFlag) Set(v string) error {
	id, tok, ok := strings.Cut(v, "=")
	id, tok = strings.TrimSpace(id), strings.TrimSpace(tok)
	if !ok || id == "" || tok == "" {
		return errors.New("expected <hostId>=<token>")
	}
	return (*f).add(id, tok)
}

func (f *hostTokenFlag) add(id, tok string) error {
	if *f == nil {
		*f = hostTokenFlag{}
	}
	if _, dup := (*f)[id]; dup {
		return fmt.Errorf("host %q is given a credential twice", id)
	}
	for other, t := range *f {
		if t == tok {
			return fmt.Errorf("hosts %q and %q are given the same credential: every host needs its own", other, id)
		}
	}
	(*f)[id] = tok
	return nil
}

// validate rejects what cannot be a remote host's credential.
func (f hostTokenFlag) validate() error {
	for id, tok := range f {
		switch {
		case id == localHostID:
			return fmt.Errorf("%s is the daemon's own host: its credential is in the local token file, not a --host-token", localHostID)
		case strings.ContainsAny(id, "/?#% \t\n"):
			return fmt.Errorf("%q is not a host id", id)
		case len(tok) < 16:
			return fmt.Errorf("the credential of host %q is shorter than 16 characters: use a long random token", id)
		}
	}
	return nil
}

// decodeHostTokensFile reads the one JSON object of --host-tokens-file,
// {"<hostId>": "<token>", ...}, token by token so a host listed twice is an
// error, as are an unknown shape and a second document.
func decodeHostTokensFile(raw []byte) (hostTokenFlag, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New(`expected one JSON object mapping a host id to its token: {"host_b": "<token>"}`)
	}
	out := hostTokenFlag{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		id, _ := keyTok.(string)
		var tok string
		if err := dec.Decode(&tok); err != nil {
			return nil, fmt.Errorf("host %q: the token must be a string", id)
		}
		if strings.TrimSpace(id) == "" || strings.TrimSpace(tok) == "" {
			return nil, errors.New("a host id and its token must not be empty")
		}
		if err := out.add(strings.TrimSpace(id), strings.TrimSpace(tok)); err != nil {
			return nil, err
		}
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return nil, err
	}
	var more json.RawMessage
	if err := dec.Decode(&more); err != io.EOF {
		return nil, errors.New("expected exactly one JSON object")
	}
	if len(out) == 0 {
		return nil, errors.New("lists no host")
	}
	return out, nil
}

// loadHostTokensFile reads --host-tokens-file. It holds credentials, so a file
// that group or others can read is refused.
func loadHostTokensFile(path string) (hostTokenFlag, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("--host-tokens-file: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("--host-tokens-file %s is readable by group or others (mode %o): it holds credentials, chmod 600 it", path, info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("--host-tokens-file: %w", err)
	}
	out, err := decodeHostTokensFile(raw)
	if err != nil {
		return nil, fmt.Errorf("--host-tokens-file %s: %w", path, err)
	}
	return out, nil
}

// mergeHostTokens joins the --host-token flags and the file into one set. A host
// may come from either, not both.
func mergeHostTokens(flagged, fromFile hostTokenFlag) (hostTokenFlag, error) {
	out := hostTokenFlag{}
	for _, src := range []hostTokenFlag{flagged, fromFile} {
		ids := make([]string, 0, len(src))
		for id := range src {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if err := out.add(id, src[id]); err != nil {
				return nil, err
			}
		}
	}
	if err := out.validate(); err != nil {
		return nil, err
	}
	return out, nil
}

// withRemoteHostTokens adds the remote hosts' credentials (hostId -> token) to
// the credential set of the API (token -> hostIds).
// A remote credential that is already some host's (host_local's, from the token
// file) is refused: one credential never speaks for two hosts.
func withRemoteHostTokens(have map[string][]string, remote map[string]string) (map[string][]string, error) {
	out := make(map[string][]string, len(have)+len(remote))
	for tok, ids := range have {
		out[tok] = ids
	}
	ids := make([]string, 0, len(remote))
	for id := range remote {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		tok := remote[id]
		if owners, taken := out[tok]; taken {
			return nil, fmt.Errorf("the credential of host %q is already the credential of host %s: no credential may speak for two hosts", id, strings.Join(owners, ","))
		}
		out[tok] = []string{id}
	}
	return out, nil
}
