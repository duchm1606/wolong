// Command fixtureharness is a fake coding-agent CLI for tests. It is compiled
// and pointed at by the live driver flags, so the runner is exercised end to end
// without any real harness binary, network or paid model call.
//
// It answers to both argv shapes the live drivers use: "exec ... -C <dir> -"
// (a writable builder) and "-p ..." (a read-only seat). The prompt arrives on
// stdin. What it does is steered by FIXTURE_* variables of its environment.
//
//	FIXTURE_BUILD   commit (default) | nocommit (edits, never runs git: the runner commits) | nochange (edits nothing) | dirty | hang | slowcommit | fail | crash_mid_edit (edits, then crashes before finishing) | ask (edits, commits nothing, and ends with FIXTURE_BUILD_SAY: a builder asking a human)
//	FIXTURE_BUILD=ask_until_ruled  like ask, but once its prompt carries a ledger ruling it builds and commits instead and asks nothing more
//	FIXTURE_BUILD_SAY  verbatim text a builder prints after its work (funnel lines: assumptions, a question)
//	FIXTURE_SCOUT_SAY  verbatim text a scout prints after its look (funnel lines)
//	FIXTURE_SCOUT_FAIL 1: the scout prints its text, then exits non-zero
//	FIXTURE_FILE    file the builder creates (default danger.txt when the prompt mentions danger, else plain.txt)
//	FIXTURE_CONTENT contents of that file (default "built by the fixture builder")
//	FIXTURE_REVIEW  clean (default) | defects | defects_once | defects_once_each (defects the first time EACH seat reviews, clean after) | none | fail
//	FIXTURE_ECHO    1: a read-only seat first echoes its whole prompt the way a CLI prints its "user" turn (header, "user", the prompt, "codex") before it answers
//	FIXTURE_SEAT    the seat id, set by the test driver (defects_once_each)
//	FIXTURE_SLEEP   duration of slowcommit / hang
//	FIXTURE_PIDFILE where hang records "<pid> <grandchild pid>"
//	FIXTURE_STATE   directory for per-run markers (defects_once)
//	FIXTURE_REVIEW_SLEEP  duration a reviewer seat takes before it answers (default none)
//	FIXTURE_PROBE   file this seat appends one line to describing where and with what it ran: "cwd=<dir> head=<git HEAD of cwd> files=<top-level files> wolong_env=<names of the WOLONG_* variables it can see>"
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func main() {
	if os.Getenv("FIXTURE_GRANDCHILD") == "1" {
		time.Sleep(10 * time.Minute)
		return
	}
	prompt, _ := io.ReadAll(os.Stdin)
	p := string(prompt)
	args := os.Args[1:]
	probe()
	if len(args) > 0 && args[0] == "exec" {
		builder(args, p)
		return
	}
	readOnly(p)
}

// probe records where the seat runs, what git commit that directory is at and
// whether any control-plane variable leaked into its environment.
func probe() {
	path := os.Getenv("FIXTURE_PROBE")
	if path == "" {
		return
	}
	cwd, _ := os.Getwd()
	head := "none"
	if out, err := exec.Command("git", "-C", cwd, "rev-parse", "HEAD").Output(); err == nil {
		head = strings.TrimSpace(string(out))
	}
	var files []string
	if entries, err := os.ReadDir(cwd); err == nil {
		for _, e := range entries {
			if e.Name() != ".git" {
				files = append(files, e.Name())
			}
		}
	}
	var leaked []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "WOLONG_") {
			leaked = append(leaked, k)
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "cwd=%s head=%s files=%s wolong_env=%s\n", cwd, head, strings.Join(files, ","), strings.Join(leaked, ","))
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func git(dir string, a ...string) {
	cmd := exec.Command("git", a...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "git %v: %v\n%s", a, err, out)
		os.Exit(4)
	}
}

func builder(args []string, prompt string) {
	dir, _ := os.Getwd()
	for i, a := range args {
		if a == "-C" && i+1 < len(args) {
			dir = args[i+1]
		}
	}
	mode := env("FIXTURE_BUILD", "commit")
	fmt.Println("builder: reading the task")
	name := env("FIXTURE_FILE", "")
	if name == "" { // the title steers it: a "danger" task touches a file the blast-radius rules match
		name = "plain.txt"
		if strings.Contains(prompt, "danger") {
			name = "danger.txt"
		}
	}
	if strings.Contains(prompt, "found defects") {
		name = "fix-" + name // the fix cycle: a second, distinct change
	}
	write := func() {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(env("FIXTURE_CONTENT", "built by the fixture builder")+"\n"), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(4)
		}
		fmt.Println("builder: wrote " + name)
	}
	ruled := mode == "ask_until_ruled" && strings.Contains(prompt, "- ledger ruling")
	defer func() {
		if say := os.Getenv("FIXTURE_BUILD_SAY"); say != "" && !ruled {
			fmt.Println(say)
		}
	}()
	switch mode {
	case "ask_until_ruled":
		write()
		if ruled {
			git(dir, "add", "-A")
			git(dir, "commit", "-q", "-m", "fixture commit: "+name)
			fmt.Println("builder: the ledger carries a ruling; committed " + name)
		} else {
			fmt.Println("builder: stopping to ask a question")
		}
	case "ask":
		write()
		fmt.Println("builder: stopping to ask a question")
	case "nochange":
		fmt.Println("builder: looked around and changed nothing")
	case "fail":
		fmt.Fprintln(os.Stderr, "builder: giving up")
		os.Exit(3)
	case "crash_mid_edit":
		write()
		fmt.Fprintln(os.Stderr, "builder: crashed half way through the edit")
		os.Exit(3)
	case "nocommit":
		write()
		fmt.Println("builder: done (forgot to commit)")
	case "dirty":
		write()
		git(dir, "add", "-A")
		git(dir, "commit", "-q", "-m", "fixture commit")
		_ = os.WriteFile(filepath.Join(dir, "leftover.txt"), []byte("x\n"), 0o644)
		fmt.Println("builder: done (left a file behind)")
	case "hang":
		gc := exec.Command(os.Args[0])
		gc.Env = append(os.Environ(), "FIXTURE_GRANDCHILD=1")
		if err := gc.Start(); err == nil {
			if pf := os.Getenv("FIXTURE_PIDFILE"); pf != "" {
				_ = os.WriteFile(pf, []byte(strconv.Itoa(os.Getpid())+" "+strconv.Itoa(gc.Process.Pid)+"\n"), 0o600)
			}
		}
		fmt.Println("builder: working (this will take a while)")
		time.Sleep(10 * time.Minute)
	case "slowcommit":
		d, _ := time.ParseDuration(env("FIXTURE_SLEEP", "1s"))
		fmt.Println("builder: working")
		time.Sleep(d)
		write()
		git(dir, "add", "-A")
		git(dir, "commit", "-q", "-m", "fixture commit")
		fmt.Println("builder: committed")
	default:
		write()
		git(dir, "add", "-A")
		git(dir, "commit", "-q", "-m", "fixture commit: "+name)
		fmt.Println("builder: committed " + name)
	}
}

func readOnly(prompt string) {
	if os.Getenv("FIXTURE_ECHO") == "1" {
		fmt.Printf("OpenAI Codex v0.146.1 (research preview)\n--------\nworkdir: /tmp/x\n--------\nuser\n%s\ncodex\n", prompt)
	}
	switch {
	case strings.Contains(prompt, "read-only scout"):
		fmt.Println("scout: looked at the repository")
		fmt.Println("scout: the work belongs in a new file at the top level")
		fmt.Println("scout: risk is low")
		if say := os.Getenv("FIXTURE_SCOUT_SAY"); say != "" {
			fmt.Println(say)
		}
		if os.Getenv("FIXTURE_SCOUT_FAIL") == "1" {
			os.Exit(3)
		}
	case strings.Contains(prompt, "independent read-only reviewer"):
		fmt.Println("reviewer: read the diff")
		if d, err := time.ParseDuration(os.Getenv("FIXTURE_REVIEW_SLEEP")); err == nil {
			time.Sleep(d)
		}
		switch env("FIXTURE_REVIEW", "clean") {
		case "fail":
			fmt.Fprintln(os.Stderr, "reviewer: crashed")
			os.Exit(3)
		case "none":
			fmt.Println("reviewer: looks fine to me")
		case "defects":
			fmt.Println("VERDICT: DEFECTS: the change misses an error path")
		case "defects_once_each":
			marker := filepath.Join(env("FIXTURE_STATE", os.TempDir()), "defects-once-"+env("FIXTURE_SEAT", "seat"))
			if _, err := os.Stat(marker); err != nil {
				_ = os.WriteFile(marker, []byte("x"), 0o600)
				fmt.Println("VERDICT: DEFECTS: the change misses an error path")
			} else {
				fmt.Println("VERDICT: CLEAN")
			}
		case "defects_once":
			marker := filepath.Join(env("FIXTURE_STATE", os.TempDir()), "defects-once")
			if _, err := os.Stat(marker); err != nil {
				_ = os.WriteFile(marker, []byte("x"), 0o600)
				fmt.Println("VERDICT: DEFECTS: the change misses an error path")
			} else {
				fmt.Println("VERDICT: CLEAN")
			}
		default:
			fmt.Println("VERDICT: CLEAN")
		}
	default:
		fmt.Println("fixture: nothing to do")
	}
}
