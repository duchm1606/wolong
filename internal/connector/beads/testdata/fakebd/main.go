// fakebd is a file-backed test fixture for the beads adapter. It implements
// the small bd CLI surface the adapter uses and stores all state in
// .beads-fake.json in its working directory. It is testdata and is never part
// of the wolong binary.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const stateFile = ".beads-fake.json"

type fakeComment struct {
	ID        string    `json:"id"`
	IssueID   string    `json:"issue_id"`
	Author    string    `json:"author"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type fakeIssue struct {
	ID          string            `json:"id"`
	Title       string            `json:"title"`
	Description string            `json:"description,omitempty"`
	Notes       string            `json:"notes,omitempty"`
	Status      string            `json:"status,omitempty"`
	IssueType   string            `json:"issue_type,omitempty"`
	CreatedBy   string            `json:"created_by,omitempty"`
	Owner       string            `json:"owner,omitempty"`
	Assignee    string            `json:"assignee,omitempty"`
	Actor       string            `json:"actor,omitempty"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
	Labels      []string          `json:"labels,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Comments    []fakeComment     `json:"comments,omitempty"`
}

type fakeState struct {
	Issues      []fakeIssue `json:"issues"`
	NextComment int         `json:"nextComment"`
}

func statePath() string {
	wd, err := os.Getwd()
	if err != nil {
		fatal("getwd: %v", err)
	}
	return filepath.Join(wd, stateFile)
}

func load() fakeState {
	raw, err := os.ReadFile(statePath())
	if os.IsNotExist(err) {
		return fakeState{Issues: []fakeIssue{}, NextComment: 1}
	}
	if err != nil {
		fatal("read state: %v", err)
	}
	var st fakeState
	if err := json.Unmarshal(raw, &st); err != nil {
		fatal("decode state: %v", err)
	}
	if st.Issues == nil {
		st.Issues = []fakeIssue{}
	}
	if st.NextComment <= 0 {
		st.NextComment = 1
		for _, issue := range st.Issues {
			for _, c := range issue.Comments {
				if n, err := strconv.Atoi(strings.TrimPrefix(c.ID, "c")); err == nil && n >= st.NextComment {
					st.NextComment = n + 1
				}
			}
		}
	}
	return st
}

func save(st fakeState) {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		fatal("encode state: %v", err)
	}
	path := statePath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		fatal("write state: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		fatal("replace state: %v", err)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func output(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		fatal("encode output: %v", err)
	}
	fmt.Println(string(raw))
}

func stripJSON(args []string) ([]string, bool) {
	out := make([]string, 0, len(args))
	jsonOut := false
	for _, arg := range args {
		if arg == "--json" {
			jsonOut = true
			continue
		}
		out = append(out, arg)
	}
	return out, jsonOut
}

func findIssue(st *fakeState, id string) *fakeIssue {
	for i := range st.Issues {
		if st.Issues[i].ID == id {
			return &st.Issues[i]
		}
	}
	return nil
}

func touch(issue *fakeIssue, actor string) time.Time {
	now := time.Now().UTC()
	issue.UpdatedAt = now
	issue.Actor = actor
	return now
}

func flagValue(args []string, i *int, name string) (string, bool) {
	arg := args[*i]
	if strings.HasPrefix(arg, name+"=") {
		return strings.TrimPrefix(arg, name+"="), true
	}
	if arg == name && *i+1 < len(args) {
		*i++
		return args[*i], true
	}
	return "", false
}

func hasLabel(issue fakeIssue, label string) bool {
	for _, have := range issue.Labels {
		if have == label {
			return true
		}
	}
	return false
}

func cmdList(args []string) {
	st := load()
	var labels []string
	for i := 0; i < len(args); i++ {
		if v, ok := flagValue(args, &i, "--label"); ok {
			labels = append(labels, v)
		}
	}
	out := []fakeIssue{}
	for _, issue := range st.Issues {
		ok := true
		for _, label := range labels {
			if !hasLabel(issue, label) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, issue)
		}
	}
	output(out)
}

func cmdShow(args []string) {
	if len(args) == 0 {
		fatal("show requires an issue id")
	}
	st := load()
	issue := findIssue(&st, args[0])
	if issue == nil {
		fatal("issue %s not found", args[0])
	}
	output([]fakeIssue{*issue})
}

func argValue(args []string, i *int, names ...string) (string, bool) {
	for _, name := range names {
		if v, ok := flagValue(args, i, name); ok {
			return v, true
		}
	}
	return "", false
}

func cmdComments(args []string) {
	if len(args) == 0 {
		fatal("comments requires an issue id")
	}
	if args[0] == "add" {
		cmdCommentsAdd(args[1:])
		return
	}
	st := load()
	issue := findIssue(&st, args[0])
	if issue == nil {
		fatal("issue %s not found", args[0])
	}
	comments := issue.Comments
	if comments == nil {
		comments = []fakeComment{}
	}
	output(comments)
}

func cmdCommentsAdd(args []string) {
	if len(args) < 2 {
		fatal("comments add requires an issue id and text")
	}
	issueID := args[0]
	text := args[1]
	author := "unknown"
	for i := 2; i < len(args); i++ {
		if v, ok := argValue(args, &i, "--author", "-a"); ok {
			author = v
			continue
		}
		if v, ok := argValue(args, &i, "--file", "-f"); ok {
			raw, err := os.ReadFile(v)
			if err != nil {
				fatal("read comment file: %v", err)
			}
			text = string(raw)
		}
	}
	st := load()
	issue := findIssue(&st, issueID)
	if issue == nil {
		fatal("issue %s not found", issueID)
	}
	now := touch(issue, author)
	comment := fakeComment{ID: fmt.Sprintf("c%d", st.NextComment), IssueID: issueID, Author: author, Text: text, CreatedAt: now}
	st.NextComment++
	issue.Comments = append(issue.Comments, comment)
	save(st)
	if os.Getenv("FAKEBD_EXIT_AFTER_WRITE") != "" {
		fatal("scripted failure after writing comment")
	}
	output(comment)
}

func cmdUpdate(args []string) {
	if len(args) == 0 {
		fatal("update requires an issue id")
	}
	issueID := args[0]
	st := load()
	issue := findIssue(&st, issueID)
	if issue == nil {
		fatal("issue %s not found", issueID)
	}
	changed := false
	for i := 1; i < len(args); i++ {
		if v, ok := argValue(args, &i, "--status", "-s"); ok {
			issue.Status = v
			changed = true
			continue
		}
		if v, ok := flagValue(args, &i, "--set-metadata"); ok {
			key, value, found := strings.Cut(v, "=")
			if !found || key == "" {
				fatal("--set-metadata requires key=value")
			}
			if issue.Metadata == nil {
				issue.Metadata = map[string]string{}
			}
			issue.Metadata[key] = value
			changed = true
			continue
		}
		if v, ok := flagValue(args, &i, "--add-label"); ok {
			if !hasLabel(*issue, v) {
				issue.Labels = append(issue.Labels, v)
			}
			changed = true
			continue
		}
		if v, ok := flagValue(args, &i, "--append-notes"); ok {
			if issue.Notes == "" {
				issue.Notes = v
			} else {
				issue.Notes += "\n" + v
			}
			changed = true
			continue
		}
	}
	if !changed {
		fatal("update requires a field update")
	}
	actor := os.Getenv("FAKEBD_ACTOR")
	if actor == "" {
		actor = "wolong"
	}
	touch(issue, actor)
	save(st)
	output([]fakeIssue{*issue})
}

func main() {
	if hang := os.Getenv("FAKEBD_HANG"); hang != "" {
		d, err := time.ParseDuration(hang)
		if err != nil {
			d = time.Hour
		}
		time.Sleep(d)
	}
	args, jsonWanted := stripJSON(os.Args[1:])
	_ = jsonWanted // this fixture emits JSON for every machine-readable command
	if len(args) == 0 {
		fatal("usage: fakebd <list|show|comments|update> ...")
	}
	if os.Getenv("FAKEBD_FAIL_LIST") != "" && args[0] == "list" {
		fatal("scripted list failure")
	}
	switch args[0] {
	case "list":
		cmdList(args[1:])
	case "show":
		cmdShow(args[1:])
	case "comments":
		cmdComments(args[1:])
	case "update":
		cmdUpdate(args[1:])
	default:
		fatal("unknown fakebd command %q", args[0])
	}
}
