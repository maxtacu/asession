package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// testAgents builds every agent on folders inside a fresh temp dir.
func testAgents(t *testing.T) (as Agents, dir string) {
	t.Helper()
	dir = t.TempDir()
	return NewAgents(Dirs{
		Claude: filepath.Join(dir, "claude"),
		Pi:     filepath.Join(dir, "pi"),
		Codex:  filepath.Join(dir, "codex"),
	}), dir
}

// testClaudePi is testAgents' claude and pi.
func testClaudePi(t *testing.T) (claude, pi *Agent, dir string) {
	t.Helper()
	as, dir := testAgents(t)
	return as.Lookup("claude"), as.Lookup("pi"), dir
}

func write(t *testing.T, path string, lines ...string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func prompts(t *testing.T, a *Agent, path string) []string {
	var out []string
	if err := a.UserPrompts(path, func(p string) bool { out = append(out, p); return true }); err != nil {
		t.Fatal(err)
	}
	return out
}

const sid = "d1d696b2-1111-4222-8333-444455556666"

func TestClaudeTranscript(t *testing.T) {
	t.Parallel()
	claude, _, dir := testClaudePi(t)
	f := write(t, filepath.Join(dir, "x", sid+".jsonl"),
		`{"type":"user","message":{"content":"<command-name>/clear</command-name>"}}`,
		`{"type":"user","message":{"content":"  why does the\n login   form submit twice?  "}}`,
		`{"type":"assistant","message":{"content":"because"}}`,
		`{"type": "user", "message": {"content": [{"type":"text","text":"second"},{"type":"image"},{"type":"text","text":"part"}]}}`,
		`not json "type":"user"`,
		`{"type":"ai-title","aiTitle":"Login bug"}`,
	)
	if got := prompts(t, claude, f); strings.Join(got, "|") != "why does the login form submit twice?|second part" {
		t.Fatalf("prompts = %q", got)
	}
	if got := claude.Describe(f); got != "Login bug" {
		t.Fatalf("ai title: Describe = %q", got)
	}
	if err := claude.SetName(f, "dark mode"); err != nil { // file has no trailing newline
		t.Fatal(err)
	}
	if got := claude.Describe(f); got != "★ dark mode" {
		t.Fatalf("custom title: Describe = %q", got)
	}
	data, _ := os.ReadFile(f)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	want := []string{
		`{"type":"custom-title","customTitle":"dark mode","sessionId":"` + sid + `"}`,
		`{"type":"agent-name","agentName":"dark mode","sessionId":"` + sid + `"}`,
	}
	if got := lines[len(lines)-2:]; got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("records = %q", got)
	}
}

func TestPiTranscript(t *testing.T) {
	t.Parallel()
	_, pi, dir := testClaudePi(t)
	f := write(t, filepath.Join(dir, "p", "2025-01-01_abcdef12-0000.jsonl"),
		`{"type":"session","id":"s1","cwd":"/home/jane/app"}`,
		`{"type":"message","id":"m1","message":{"role":"user","content":[{"type":"text","text":"write a compose file"}]}}`,
		`{"type":"session_info","id":"i1","name":"old"}`,
		`{"type":"session_info","id":"i2","name":""}`,
		``,
	)
	if got := pi.Describe(f); got != "write a compose file" {
		t.Fatalf("an empty name clears it: Describe = %q", got)
	}
	if got := Cwd(f); got != "/home/jane/app" {
		t.Fatalf("Cwd = %q", got)
	}
	if got := pi.ShortID(f); got != "abcdef12" {
		t.Fatalf("ShortID = %q", got)
	}
	if err := pi.SetName(f, "compose <db>"); err != nil {
		t.Fatal(err)
	}
	if got := pi.CustomName(f); got != "compose <db>" {
		t.Fatalf("CustomName = %q", got)
	}
	data, _ := os.ReadFile(f)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["parentId"] != "i2" || rec["type"] != "session_info" || len(rec["id"].(string)) != 8 {
		t.Fatalf("record = %v", rec)
	}
	// exact bytes: field order, compact JSON, name unescaped, like pi writes it
	want := regexp.MustCompile(`^\{"type":"session_info","id":"[0-9a-f]{8}","parentId":"i2","timestamp":"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z","name":"compose <db>"\}$`)
	if !want.MatchString(lines[len(lines)-1]) {
		t.Fatalf("record bytes = %s", lines[len(lines)-1])
	}
}

func TestSessionIDAndResume(t *testing.T) {
	t.Parallel()
	claude, pi, _ := testClaudePi(t)
	cf := "/c/proj/" + sid + ".jsonl"
	pf := "/p/proj/2025-01-01T10-00-00-000Z_abcdef12-0000.jsonl"
	for _, c := range []struct {
		a          *Agent
		path, want string
	}{
		{claude, cf, sid},
		{pi, pf, "abcdef12-0000"},
		{pi, "/p/proj/nounderscore.jsonl", "nounderscore"},
	} {
		if got := c.a.SessionID(c.path); got != c.want {
			t.Errorf("%s SessionID(%s) = %q, want %q", c.a.Name, c.path, got, c.want)
		}
	}
	if got := strings.Join(claude.ResumeCommand(cf), " "); got != "claude --resume "+sid {
		t.Errorf("claude resume = %q", got)
	}
	if got := strings.Join(pi.ResumeCommand(pf), " "); got != "pi --session "+pf {
		t.Errorf("pi resume = %q", got)
	}
	codex := NewAgents(Dirs{}).Lookup("codex")
	xf := "/x/2026/11/26/rollout-2026-11-26T10-39-25-" + sid + ".jsonl"
	if got := codex.SessionID(xf); got != sid {
		t.Errorf("codex SessionID = %q", got)
	}
	if got := strings.Join(codex.ResumeCommand(xf), " "); got != "codex resume "+sid {
		t.Errorf("codex resume = %q", got)
	}
	var ran []string
	out, err := pi.RunEphemeral([]string{"-p", "hi"}, func(argv []string) (Process, error) {
		ran = argv
		return doneProcess(3), nil
	})
	if err != nil || out.ExitCode != 3 || strings.Join(ran, " ") != "pi --no-session -p hi" {
		t.Errorf("pi ephemeral ran %q: %+v, %v", ran, out, err)
	}
}

// doneProcess is a Process that has already exited with code.
func doneProcess(code int) Process {
	done := make(chan int, 1)
	done <- code
	return fakeDone{done}
}

type fakeDone struct{ done chan int }

func (f fakeDone) Pid() int         { return 1 }
func (f fakeDone) Done() <-chan int { return f.done }

func TestProjectLabels(t *testing.T) {
	t.Parallel()
	names := []string{"-Users-jane-doe-src-webapp", "--Users-jane.doe-src-homelab--", "-Users-jane-doe-src-api-server"}
	strip := CommonDepth(names)
	if strip != 4 {
		t.Fatalf("CommonDepth = %d", strip)
	}
	got := []string{}
	for _, n := range names {
		got = append(got, ShortProject(n, strip))
	}
	if strings.Join(got, ",") != "webapp,homelab,api-server" {
		t.Fatalf("ShortProject = %v", got)
	}
	if CommonDepth(names[:1]) != 0 || ShortProject("-a-b", 9) != "b" {
		t.Fatal("edge cases")
	}
	if ClaudeSlug("/home/jane.doe/x") != "-home-jane-doe-x" || PiSlug("/home/jane.doe/x") != "--home-jane.doe-x--" {
		t.Fatal("slugs")
	}
}

func TestListTrashRestore(t *testing.T) {
	t.Parallel()
	as, dir := testAgents(t)
	claude, pi := as.Lookup("claude"), as.Lookup("pi")
	a := write(t, filepath.Join(claude.Root, "-proj-a", sid+".jsonl"), `{"type":"user","message":{"content":"hi"}}`)
	b := write(t, filepath.Join(pi.Root, "--proj-b--", "t_bbbbbbbb.jsonl"), `{}`)
	write(t, filepath.Join(claude.Root, "-proj-a", "memory", "MEMORY.md"), "keep")
	write(t, filepath.Join(pi.Root, "--proj-b--", "x.journal"), "keep")
	_ = dir

	all := List(as, nil)
	if len(all) != 2 {
		t.Fatalf("List = %d sessions", len(all))
	}
	if got := List(as, []string{"proj-b"}); len(got) != 1 || got[0].Path != b {
		t.Fatalf("filtered List = %v", got)
	}

	report, err := Remove([]Target{{claude, a}, {pi, b}}, false)
	if err != nil || !strings.HasPrefix(report, "Moved 2 session(s) to trash.") {
		t.Fatalf("Remove = %q, %v", report, err)
	}
	if len(List(as, nil)) != 0 {
		t.Fatal("trashed sessions still listed")
	}
	trashed := ListTrash(as)
	if len(trashed) != 2 {
		t.Fatalf("ListTrash = %v", trashed)
	}
	for _, tr := range trashed {
		if _, err := Restore(tr.Target); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{a, b} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("not restored: %v", err)
		}
	}

	if _, err := Remove([]Target{{claude, a}}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a); !os.IsNotExist(err) || len(ListTrash([]*Agent{claude})) != 0 {
		t.Fatal("purge must delete without a trash copy")
	}
}

func TestFolderMovePreservesOccupiedDestination(t *testing.T) {
	t.Parallel()
	claude, pi, _ := testClaudePi(t)
	for _, a := range []*Agent{claude, pi} {
		t.Run(a.Name, func(t *testing.T) {
			const batch = "20260101-000000"
			live := write(t, filepath.Join(a.Root, "project", "session.jsonl"), "live")
			trash := write(t, filepath.Join(a.Trash, batch, "project", "session.jsonl"), "archived")
			checkBoth := func(err error) {
				t.Helper()
				if !os.IsExist(err) {
					t.Fatalf("expected destination collision, got %v", err)
				}
				for path, want := range map[string]string{live: "live", trash: "archived"} {
					got, err := os.ReadFile(path)
					if err != nil || string(got) != want {
						t.Fatalf("read %s = %q, %v; want %q", path, got, err, want)
					}
				}
			}
			checkBoth(a.layout.remove(a, live, false, batch))
			_, err := Restore(Target{a, trash})
			checkBoth(err)
		})
	}
}

// The picker's rows were checked byte for byte against the original Python
// version; these were captured from it on 2026-11-25, before it was removed.
func TestRowsKeepTheirFormat(t *testing.T) {
	t.Parallel()
	now := time.Unix(1795000000, 0).UTC()
	mb := func(m float64) int64 { return int64(m * 1048576) }
	claude, pi, _ := testClaudePi(t)
	ss := []Session{
		{Agent: claude, Path: "/x/-Users-jane-src-webapp/d1d696b2-1111-4222-8333-444455556666.jsonl",
			Project: "-Users-jane-src-webapp", ModTime: now.Add(-time.Minute), Size: mb(0.8),
			About: "why does the login form submit twice?"},
		{Agent: pi, Path: "/x/--Users-jane-src-homelab--/2025-01-01T10-00-00_01a1fb4d-0000.jsonl",
			Project: "--Users-jane-src-homelab--", ModTime: now.Add(-72 * time.Hour), Size: mb(1234.56),
			About: "★ dark mode 日本語"},
		{Agent: claude, Path: "/x/-Users-jane-src-a-very-long-project-name-indeed/a55a7ccb-0000.jsonl",
			Project: "-Users-jane-src-a-very-long-project-name-indeed", ModTime: now.Add(-2 * time.Minute), Size: mb(0.04),
			About: "(no plain prompt)"},
	}
	strip := CommonDepth(Projects(ss))
	if strip != 3 {
		t.Fatalf("strip = %d", strip)
	}
	rows := []string{
		"*Nov 18 11:05      0.8MB  claude  webapp                  d1d696b2  why does the login form submit twice?",
		" Nov 15 11:06   1234.6MB  pi      homelab                 01a1fb4d  ★ dark mode 日本語",
		" Nov 18 11:04      0.0MB  claude  a-very-long-project-na  a55a7ccb  (no plain prompt)",
	}
	trash := []string{
		"20261125-101500    claude webapp                   d1d696b2",
		"20261125-101500    pi     homelab                  01a1fb4d",
		"20261125-101500    claude a-very-long-project-name a55a7ccb",
	}
	for i, s := range ss {
		if got := Row(s, now, strip); got != rows[i] {
			t.Errorf("Row:\n got %q\nwant %q", got, rows[i])
		}
		tr := Trashed{Target{s.Agent, s.Path}, "20261125-101500", s.Project}
		if got := TrashRow(tr, strip); got != trash[i] {
			t.Errorf("TrashRow:\n got %q\nwant %q", got, trash[i])
		}
	}
}

func TestProjectColumnAlignsWithIDHeader(t *testing.T) {
	t.Parallel()
	a := NewAgents(Dirs{}).Lookup("claude")
	now := time.Now()
	for _, project := range []string{"日本語", strings.Repeat("界", 20), strings.Repeat("x", 32)} {
		s := Session{Agent: a, Project: project, Path: "deadbeef.jsonl", ModTime: now}
		for header, row := range map[string]string{
			RowHeader:      Row(s, now, 0),
			TrashRowHeader: TrashRow(Trashed{Target{a, s.Path}, "20261125-101500", project}, 0),
		} {
			beforeID, _, found := strings.Cut(row, "deadbeef")
			if !found || ansi.StringWidth(beforeID) != strings.Index(header, "ID") {
				t.Errorf("misaligned ID for %q:\n%s\n%s", project, header, row)
			}
		}
	}
}

// DefaultDirs reads the same environment the agents do: empty means the
// default, a leading ~ is the home folder, anything else is taken as is.
func TestDefaultDirs(t *testing.T) {
	home, _ := os.UserHomeDir()
	for _, c := range []struct{ env, want string }{
		{"", filepath.Join(home, ".claude")},
		{"~", home},
		{"~/alt/claude", filepath.Join(home, "alt", "claude")},
		{"/etc/claude", "/etc/claude"},
		{"rel/claude", "rel/claude"},
		{"~user/x", "~user/x"},
	} {
		t.Setenv("CLAUDE_CONFIG_DIR", c.env)
		t.Setenv("CODEX_HOME", strings.Replace(c.env, "claude", "codex", 1))
		d := DefaultDirs()
		if d.Claude != c.want || d.Codex != strings.Replace(strings.Replace(c.want, "claude", "codex", 1), ".claude", ".codex", 1) {
			t.Errorf("env %q: dirs = %+v, want claude %q", c.env, d, c.want)
		}
		if d.Pi != filepath.Join(home, ".pi", "agent") {
			t.Errorf("pi = %q", d.Pi)
		}
	}
}

func TestNewAgentsKeepEverythingInTheirDirs(t *testing.T) {
	t.Parallel()
	as := NewAgents(Dirs{Claude: "/c", Pi: "/p", Codex: "/x"})
	want := map[string][3]string{
		"claude": {"/c", "/c/projects", "/c/deleted-sessions"},
		"pi":     {"/p", "/p/sessions", "/p/deleted-sessions"},
		"codex":  {"/x", "/x/sessions", "/x/archived_sessions"},
	}
	var names []string
	for _, a := range as {
		names = append(names, a.Name)
		if got := [3]string{a.Dir, a.Root, a.Trash}; got != want[a.Name] {
			t.Errorf("%s: dir, root, trash = %q, want %q", a.Name, got, want[a.Name])
		}
	}
	if strings.Join(names, " ") != "claude pi codex" || as.Lookup("pi") != as[1] || as.Lookup("nope") != nil {
		t.Fatalf("agents = %v", names)
	}
	if NewAgents(Dirs{}).Lookup("claude") == as.Lookup("claude") {
		t.Fatal("each NewAgents must build its own agents")
	}
}

// Not parallel: every List drops the cache entries it didn't see.
func TestListCachesDescriptions(t *testing.T) {
	as, _ := testAgents(t)
	claude := as.Lookup("claude")
	f := write(t, filepath.Join(claude.Root, "-proj-cache", sid+".jsonl"), `{"type":"user","message":{"content":"hi"}}`)
	if got := List(as, []string{"proj-cache"}); len(got) != 1 || got[0].About != "hi" {
		t.Fatalf("List = %v", got)
	}
	// same mtime and size: the cached description is returned, the file is not reread
	describeCache.Lock()
	c := describeCache.m[f]
	c.about = "cached"
	describeCache.m[f] = c
	describeCache.Unlock()
	if got := List(as, []string{"proj-cache"}); got[0].About != "cached" {
		t.Fatalf("unchanged file: About = %q", got[0].About)
	}
	// a rename appends to the transcript, which invalidates the entry
	if err := claude.SetName(f, "dark mode"); err != nil {
		t.Fatal(err)
	}
	if got := List(as, []string{"proj-cache"}); got[0].About != "★ dark mode" {
		t.Fatalf("renamed: About = %q", got[0].About)
	}
}

func TestWorking(t *testing.T) {
	t.Parallel()
	as, _ := testAgents(t)
	cases := []struct {
		agent, name, body string
		want              bool
	}{
		{"claude", "prompt", `{"type":"user","message":{"content":"hi"}}`, true},
		{"claude", "tool", `{"type":"assistant","message":{"stop_reason":"tool_use"}}`, true},
		{"claude", "done", `{"type":"assistant","message":{"stop_reason":"end_turn"}}` + "\n" + `{"type":"system","subtype":"turn_duration"}`, false},
		{"claude", "interrupted", `{"type":"assistant","message":{"stop_reason":null}}` + "\n" + `{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`, false},
		{"claude", "slash", `{"type":"assistant","message":{"stop_reason":"end_turn"}}` + "\n" + `{"type":"user","message":{"content":"<local-command-stdout>ok</local-command-stdout>"}}`, false},
		{"pi", "tool", `{"type":"message","message":{"role":"assistant","stopReason":"toolUse"}}`, true},
		{"pi", "done", `{"type":"message","message":{"role":"assistant","stopReason":"stop"}}` + "\n" + `{"type":"session_info","name":"x"}`, false},
		{"codex", "started", `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n" + `{"type":"event_msg","payload":{"type":"token_count"}}`, true},
		{"codex", "done", `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n" + `{"type":"event_msg","payload":{"type":"task_complete"}}`, false},
	}
	for _, c := range cases {
		f := write(t, filepath.Join(t.TempDir(), c.name+".jsonl"), c.body)
		if got := as.Lookup(c.agent).Working(f); got != c.want {
			t.Errorf("%s %s: Working = %v", c.agent, c.name, got)
		}
	}
}

func TestGroupsKeepUnreadableFile(t *testing.T) {
	t.Parallel()
	g := Groups{File: write(t, filepath.Join(t.TempDir(), "groups.json"), "{not json")}
	if err := g.Set([]string{"claude:x"}, "web"); err == nil {
		t.Fatal("Set on a corrupt file must fail")
	}
	if data, _ := os.ReadFile(g.File); string(data) != "{not json" {
		t.Fatalf("corrupt file overwritten: %q", data)
	}
}

func TestTurns(t *testing.T) {
	t.Parallel()
	as, dir := testAgents(t)
	cases := []struct {
		agent string
		lines []string
	}{
		{"claude", []string{
			`{"type":"assistant","message":{"content":[{"type":"text","text":"before any prompt"}]}}`,
			`{"type":"user","message":{"content":"hi"}}`,
			`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"hmm"}]}}`,
			`{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"subagent"}]}}`,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash"}]}}`,
			`{"type":"user","message":{"content":[{"type":"tool_result","content":"out"}]}}`,
			`{"type":"assistant","message":{"content":[{"type":"text","text":"line one\nline two"}]}}`,
		}},
		{"pi", []string{
			`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`,
			`{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"toolCall"}]}}`,
			`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"line one\nline two"}]}}`,
		}},
		{"codex", []string{
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"hi"}]}}}`,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"Reasoning","summary_text":["hmm"],"raw_content":[]}}}`,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","content":[{"type":"Text","text":"line one\nline two"}]}}}`,
		}},
	}
	for _, c := range cases {
		path := write(t, filepath.Join(dir, c.agent+".jsonl"), c.lines...)
		turns, err := as.Lookup(c.agent).Turns(path)
		want := []Turn{{Prompt: "hi", Thinking: "hmm", Reply: "line one\nline two"}}
		if err != nil || !reflect.DeepEqual(turns, want) {
			t.Errorf("%s: got %q, %v; want %q", c.agent, turns, err, want)
		}
	}
}
