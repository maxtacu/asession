package session

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The test binary doubles as a fake codex: with ASESSION_FAKE_CODEX set to a
// log file it records its argv (and app-server requests) there and answers.
func TestMain(m *testing.M) {
	if log := os.Getenv("ASESSION_FAKE_CODEX"); log != "" {
		os.Exit(fakeCodex(log, os.Args[1:]))
	}
	os.Exit(m.Run())
}

const (
	missingID = "00000000-0000-0000-0000-000000000000"
	startedID = "01a21780-9285-7be0-b08a-c7657fe891cf"
)

func fakeCodex(log string, args []string) int {
	f, _ := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	defer f.Close()
	fmt.Fprintln(f, strings.Join(args, " "))
	if len(args) == 0 || args[0] != "app-server" {
		if slices.Contains(args, missingID) {
			fmt.Println("Error: No session found matching '" + missingID + "'.")
			return 1
		}
		return 0
	}
	r := bufio.NewReader(os.Stdin)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return 0
		}
		var req struct {
			ID     *int           `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.Unmarshal(line, &req)
		if req.ID == nil {
			continue
		}
		fmt.Fprintf(f, "rpc %s %v\n", req.Method, req.Params)
		// noise first: a notification and a server request reusing the same id
		fmt.Printf(`{"method":"thread/started","params":{}}`+"\n"+`{"id":%d,"method":"item/approve","params":{}}`+"\n", *req.ID)
		switch {
		case req.Params["threadId"] == missingID:
			fmt.Printf(`{"id":%d,"error":{"code":-32600,"message":"no rollout found for thread id %s"}}`+"\n", *req.ID, missingID)
		case req.Method == "thread/start":
			fmt.Printf(`{"id":%d,"result":{"thread":{"id":"%s"}}}`+"\n", *req.ID, startedID)
		default:
			fmt.Printf(`{"id":%d,"result":{}}`+"\n", *req.ID)
		}
	}
}

// fakeCodexHome points the codex agent and binary at a temp directory and
// returns the agent, its home and the fake binary's log.
func fakeCodexHome(t *testing.T) (codex *Agent, dir, log string) {
	t.Helper()
	dir, _ = filepath.EvalSymlinks(t.TempDir())
	codex = Lookup("codex")
	root, trash, bin := codex.Root, codex.Trash, codex.bin
	codex.Root, codex.Trash = filepath.Join(dir, "sessions"), filepath.Join(dir, "archived_sessions")
	codex.Dir, codex.bin = dir, os.Args[0]
	log = filepath.Join(dir, "codex.log")
	t.Setenv("ASESSION_FAKE_CODEX", log)
	saved := codex.Dir
	t.Cleanup(func() { codex.Root, codex.Trash, codex.bin, codex.Dir = root, trash, bin, saved })
	return codex, dir, log
}

func codexLog(t *testing.T, log string) []string {
	data, _ := os.ReadFile(log)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func rollout(t *testing.T, dir, id, cwd string, lines ...string) string {
	meta := `{"timestamp":"2026-11-26T10:39:25.836Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `"}}`
	return write(t, filepath.Join(dir, "rollout-2026-11-26T10-39-25-"+id+".jsonl"), append([]string{meta}, lines...)...)
}

func TestCodexTranscript(t *testing.T) {
	codex, dir, _ := fakeCodexHome(t)
	day := filepath.Join(codex.Root, "2026", "11", "26")
	f := rollout(t, day, sid, "/home/jane/app",
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions"}]}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"fix  the\nbuild"}]}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","content":[{"type":"Text","text":"done"}]}}}`,
	)
	write(t, filepath.Join(day, "rollout-2026-11-26T09-00-00-"+startedID+".jsonl.zst"), "compressed")
	write(t, filepath.Join(dir, "session_index.jsonl"),
		`{"id":"`+sid+`","thread_name":"old","updated_at":"x"}`,
		`{"id":"`+startedID+`","thread_name":"other","updated_at":"x"}`,
		`{"id":"`+sid+`","thread_name":" Fix build ","updated_at":"x"}`)

	ss := List([]*Agent{codex}, []string{ClaudeSlug("/home/jane/app")})
	if len(ss) != 1 || ss[0].Path != f || ss[0].Project != "-home-jane-app" {
		t.Fatalf("List = %+v (compressed files are skipped, project is the cwd's slug)", ss)
	}
	if got := prompts(t, codex, f); strings.Join(got, "|") != "fix the build" {
		t.Fatalf("prompts = %q", got)
	}
	if got := ss[0].About; got != "★ Fix build" {
		t.Fatalf("About = %q", got)
	}
	if got := Cwd(f); got != "/home/jane/app" {
		t.Fatalf("Cwd = %q", got)
	}
	if got := codex.ShortID(f); got != sid[:8] {
		t.Fatalf("ShortID = %q", got)
	}
	_ = os.Remove(filepath.Join(dir, "session_index.jsonl"))
	if got := codex.Describe(f); got != "fix the build" {
		t.Fatalf("no index: Describe = %q", got)
	}
}

func TestCodexListingSharesAndRefreshesNames(t *testing.T) {
	original, dir, _ := fakeCodexHome(t)
	a := *original
	first := rollout(t, a.Root, sid, "/app", `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"text":"first prompt"}]}}}`)
	second := rollout(t, a.Root, startedID, "/app")
	index := filepath.Join(dir, "session_index.jsonl")
	old := `{"id":"` + sid + `","thread_name":"old"}`
	other := `{"id":"` + startedID + `","thread_name":"other"}`
	write(t, index, old, other)
	var scans int
	a.indexedNames = func(agent *Agent, onlyID string) (map[string]string, error) {
		scans++
		return codexNames(agent, onlyID)
	}
	list := func(filter string) map[string]string {
		rows := map[string]string{}
		for _, s := range List([]*Agent{&a}, []string{filter}) {
			rows[s.Path] = s.About
		}
		return rows
	}
	if rows := list("missing"); len(rows) != 0 || scans != 0 {
		t.Fatalf("empty listing: %v, %d scans", rows, scans)
	}
	if rows := list("app"); rows[first] != "★ old" || rows[second] != "★ other" || scans != 1 {
		t.Fatalf("initial listing: %v, %d scans", rows, scans)
	}
	write(t, index, old, other, `{"id":"`+sid+`","thread_name":" "}`)
	if rows := list("app"); rows[first] != "first prompt" || rows[second] != "★ other" || scans != 2 {
		t.Fatalf("refreshed listing: %v, %d scans", rows, scans)
	}
}

func TestCodexGoesThroughCodex(t *testing.T) {
	codex, _, log := fakeCodexHome(t)
	f := rollout(t, filepath.Join(codex.Root, "2026", "11", "26"), sid, "/w")
	if _, err := Remove([]Target{{codex, f}}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := Remove([]Target{{codex, f}}, true); err != nil {
		t.Fatal(err)
	}
	a := rollout(t, codex.Trash, sid, "/w")
	tr := ListTrash([]*Agent{codex})
	if len(tr) != 1 || tr[0].Path != a || tr[0].Project != "-w" {
		t.Fatalf("ListTrash = %+v", tr)
	}
	dest, err := Restore(tr[0].Target)
	if err != nil || dest != filepath.Join(codex.Root, "2026", "11", "26", filepath.Base(a)) {
		t.Fatalf("Restore = %q, %v", dest, err)
	}
	if err := codex.SetName(f, "new <name>"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"archive " + sid,
		"delete --force " + sid,
		"unarchive " + sid,
		"app-server",
		"rpc initialize map[clientInfo:map[name:asession version:1]]",
		"rpc thread/resume map[threadId:" + sid + "]",
		"rpc thread/name/set map[name:new <name> threadId:" + sid + "]",
	}
	if got := codexLog(t, log); !slices.Equal(got, want) {
		t.Fatalf("codex calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	m := rollout(t, codex.Root, missingID, "/w")
	if _, err := Remove([]Target{{codex, m}}, false); err == nil || !strings.Contains(err.Error(), "No session found") {
		t.Fatalf("archive of an unknown session: %v", err)
	}
	if err := codex.SetName(m, "x"); err == nil || !strings.Contains(err.Error(), "no rollout found") {
		t.Fatalf("rename of an unknown session: %v", err)
	}
}

func TestCodexEphemeral(t *testing.T) {
	codex, dir, log := fakeCodexHome(t)
	work := filepath.Join(dir, "work")
	_ = os.MkdirAll(work, 0o755)
	t.Chdir(work)
	day := filepath.Join(codex.Root, "2026", "11", "26")
	rollout(t, day, sid, work) // existed before: never reported
	other := "01a21781-0000-7000-8000-000000000000"

	var ran []string
	out, err := codex.RunEphemeral([]string{"-m", "o3"}, func(argv []string) (Process, error) {
		ran = argv
		rollout(t, day, startedID, work)
		rollout(t, day, other, work)                      // a /new during the run
		rollout(t, day, missingID[:35]+"1", "/elsewhere") // another project
		return doneProcess(4), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ran, " ") != "codex resume "+startedID+" -m o3" {
		t.Fatalf("ran %q", ran)
	}
	if out.ExitCode != 4 || !slices.Equal(out.Erased, []string{startedID}) || !slices.Equal(out.Unclaimed, []string{other}) || out.EraseErrors != nil {
		t.Fatalf("outcome = %+v", out)
	}
	calls := codexLog(t, log)
	if !slices.Contains(calls, "rpc thread/start map[cwd:"+work+"]") || calls[len(calls)-1] != "delete --force "+startedID {
		t.Fatalf("codex calls: %q", calls)
	}
}
