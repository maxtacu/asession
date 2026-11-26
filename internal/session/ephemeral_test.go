package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests go through Ephemeral.Run only. A fake process stands in for the
// claude binary: while "running" it writes into a temp Claude home what the
// real Claude would, then exits, deleting its sessions/<pid>.json like Claude.
// The test drives Run's checks itself (fixture.poll), so nothing depends on timing.

type fakeProcess struct {
	pid  int
	done chan int
}

func (p *fakeProcess) Pid() int         { return p.pid }
func (p *fakeProcess) Done() <-chan int { return p.done }

type fixture struct {
	t     *testing.T
	pid   int // of the fake claude
	home  ClaudeHome
	ticks chan time.Time
	calls int
}

func newFixture(t *testing.T) *fixture {
	return newFixtureAt(t, t.TempDir())
}

func newFixtureAt(t *testing.T, dir string) *fixture {
	return &fixture{t: t, pid: 4242, home: ClaudeHome{Dir: dir}, ticks: make(chan time.Time)}
}

// poll returns once Run has looked at the disk after everything written so far:
// the first tick is taken only while Run waits, so the check after it sees our
// writes, and the second tick is taken only once that check has finished.
// (A third check starts right after; it may overlap whatever the script writes next.)
func (f *fixture) poll() {
	f.ticks <- time.Time{}
	f.ticks <- time.Time{}
}

// run starts an ephemeral session whose fake claude runs script with the
// session id it was given, then exits with code.
func (f *fixture) run(args []string, code int, script func(sid string)) Outcome {
	f.t.Helper()
	out, err := f.ephemeral(code, script).Run(args)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) ephemeral(code int, script func(sid string)) Ephemeral {
	return Ephemeral{Home: f.home, Ticks: f.ticks, Launch: func(sid string, _ []string) (Process, error) {
		f.calls++
		p := &fakeProcess{pid: f.pid, done: make(chan int, 1)}
		go func() {
			script(sid)
			os.Remove(f.path("sessions", fmt.Sprintf("%d.json", f.pid))) // Claude removes it on exit
			p.done <- code
		}()
		return p, nil
	}}
}

func (f *fixture) path(parts ...string) string {
	return filepath.Join(append([]string{f.home.Dir}, parts...)...)
}

// write reports failures with Error, not Fatal: scripts run on the fake
// process's goroutine, and stopping that goroutine would leave Run waiting forever.
func (f *fixture) write(content string, parts ...string) string {
	f.t.Helper()
	p := f.path(parts...)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Error(err)
	} else if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Error(err)
	}
	return p
}

func (f *fixture) appendTo(content string, parts ...string) {
	f.t.Helper()
	old, _ := os.ReadFile(f.path(parts...))
	f.write(string(old)+content, parts...)
}

// session writes everything Claude keeps for a session id: a transcript, its
// per-session folders and a prompt-history line.
func (f *fixture) session(project, sid string, lines ...string) {
	f.write(strings.Join(append([]string{`{"type":"user","message":{"content":"hi"}}`}, lines...), "\n")+"\n",
		"projects", project, sid+".jsonl")
	f.write("x", "projects", project, sid, "subagents", "a.jsonl")
	f.write("x", "file-history", sid, "f")
	f.write("x", "session-env", sid, "f")
	f.write("x", "todos", sid+"-agent.json")
	f.appendTo(historyLine(sid), "history.jsonl")
}

func historyLine(sid string) string {
	return `{"display":"hi","project":"/p","sessionId":"` + sid + `"}` + "\n"
}

// current records sid as the process's current session, as Claude does on start and on /clear.
func (f *fixture) current(sid string) {
	f.write(fmt.Sprintf(`{"pid":%d,"sessionId":"%s"}`, f.pid, sid), "sessions", fmt.Sprintf("%d.json", f.pid))
}

func (f *fixture) exists(parts ...string) bool {
	_, err := os.Stat(f.path(parts...))
	return err == nil
}

// intact fails unless everything session() wrote for sid is still there.
func (f *fixture) intact(project, sid string) {
	f.t.Helper()
	for _, p := range [][]string{
		{"projects", project, sid + ".jsonl"},
		{"projects", project, sid},
		{"file-history", sid},
		{"session-env", sid},
		{"todos", sid + "-agent.json"},
	} {
		if !f.exists(p...) {
			f.t.Errorf("%s was erased", filepath.Join(p...))
		}
	}
	if hist, _ := os.ReadFile(f.path("history.jsonl")); !strings.Contains(string(hist), historyLine(sid)) {
		f.t.Errorf("history line of %s was erased", sid)
	}
}

// gone fails unless everything session() wrote for sid has been erased.
func (f *fixture) gone(project, sid string) {
	f.t.Helper()
	for _, p := range [][]string{
		{"projects", project, sid + ".jsonl"},
		{"projects", project, sid},
		{"file-history", sid},
		{"session-env", sid},
		{"todos", sid + "-agent.json"},
	} {
		if f.exists(p...) {
			f.t.Errorf("%s survived", filepath.Join(p...))
		}
	}
	if hist, _ := os.ReadFile(f.path("history.jsonl")); strings.Contains(string(hist), sid) {
		f.t.Errorf("history line of %s survived", sid)
	}
}

func erased(out Outcome, sid string) bool {
	for _, id := range out.Erased {
		if id == sid {
			return true
		}
	}
	return false
}

const (
	old    = "aaaaaaaa-1111-4222-8333-444455556666" // a session from before the launch
	second = "bbbbbbbb-1111-4222-8333-444455556666"
	third  = "cccccccc-1111-4222-8333-444455556666"
)

func TestEphemeralErasesEverythingItCreated(t *testing.T) {
	f := newFixture(t)
	f.session("-old-proj", old)

	var sid string
	out := f.run(nil, 0, func(id string) {
		sid = id
		f.current(id)
		f.session("-new-proj", id)
		f.appendTo(historyLine(old), "history.jsonl") // another session's line after ours
	})

	if out.ExitCode != 0 || len(out.Kept) != 0 || len(out.Erased) != 1 || out.Erased[0] != sid || len(out.EraseErrors) != 0 {
		t.Fatalf("outcome = %+v", out)
	}
	f.gone("-new-proj", sid)
	if f.exists("projects", "-new-proj") {
		t.Error("the project folder the session created and left empty survived")
	}
	f.intact("-old-proj", old)
	if hist, _ := os.ReadFile(f.path("history.jsonl")); string(hist) != historyLine(old)+historyLine(old) {
		t.Errorf("history = %q", hist)
	}
}

func TestEphemeralFollowsClear(t *testing.T) {
	f := newFixture(t)
	f.write("x", "projects", "-p", "unrelated.txt") // keeps the project folder alive

	var first string
	out := f.run(nil, 0, func(id string) {
		first = id
		f.current(id)
		f.session("-p", id)
		f.poll()
		f.current(second) // /clear
		f.session("-p", second)
		f.poll()
		f.current(third) // /clear again
		f.session("-p", third)
		f.poll()
	})

	if len(out.Erased) != 3 || !erased(out, first) || !erased(out, second) || !erased(out, third) {
		t.Fatalf("erased = %v", out.Erased)
	}
	f.gone("-p", first)
	f.gone("-p", second)
	f.gone("-p", third)
	if !f.exists("projects", "-p", "unrelated.txt") {
		t.Error("a project folder that still holds files must stay")
	}
}

func TestEphemeralKeepsRenamedSession(t *testing.T) {
	f := newFixture(t)
	var sid string
	out := f.run(nil, 0, func(id string) {
		sid = id
		f.current(id)
		f.session("-p", id, `{"type":"custom-title","customTitle":"keep me","sessionId":"`+id+`"}`)
	})
	if len(out.Erased) != 0 || len(out.Kept) != 1 || out.Kept[0] != (KeptSession{sid, "keep me"}) {
		t.Fatalf("outcome = %+v", out)
	}
	f.intact("-p", sid)
}

func TestEphemeralNeverErasesAResumedSession(t *testing.T) {
	f := newFixture(t)
	f.session("-old-proj", old)
	out := f.run(nil, 0, func(string) {
		f.current(old) // /resume of an old session from inside the ephemeral one
		f.appendTo(`{"type":"user","message":{"content":"more"}}`+"\n", "projects", "-old-proj", old+".jsonl")
		f.poll()
	})
	if erased(out, old) {
		t.Fatalf("erased = %v", out.Erased)
	}
	f.intact("-old-proj", old)
}

func TestEphemeralNeverErasesASessionCreatedElsewhereMeanwhile(t *testing.T) {
	f := newFixture(t)
	out := f.run(nil, 0, func(id string) {
		f.current(id)
		f.poll()
		f.session("-other", second) // a plain claude in another terminal starts a session
		f.poll()
		f.current(second) // ...and it is /resume-d from inside the ephemeral one
		f.poll()
	})
	if erased(out, second) {
		t.Fatalf("erased = %v", out.Erased)
	}
	f.intact("-other", second)
}

func TestEphemeralConfigDirWithGlobCharacters(t *testing.T) {
	f := newFixtureAt(t, filepath.Join(t.TempDir(), "[work] *?", ".claude"))
	f.session("-old-proj", old)
	var sid string
	out := f.run(nil, 0, func(id string) {
		sid = id
		f.current(id)
		f.session("-p", id)
		f.poll()
		f.current(old)
		f.poll()
	})
	if erased(out, old) || !erased(out, sid) {
		t.Fatalf("erased = %v", out.Erased)
	}
	f.intact("-old-proj", old)
	f.gone("-p", sid)
}

func TestEphemeralIgnoresGarbageInTheRegistry(t *testing.T) {
	for _, registry := range []string{`{"sessionId":"*"}`, `not json`, `{"sessionId":"../x"}`} {
		f := newFixture(t)
		f.session("-old-proj", old)
		out := f.run(nil, 0, func(string) {
			f.write(registry, "sessions", fmt.Sprintf("%d.json", f.pid))
			f.poll()
		})
		if len(out.Erased) != 1 || erased(out, old) {
			t.Errorf("registry %q: outcome = %+v", registry, out)
		}
		f.intact("-old-proj", old)
	}
}

func TestEphemeralRefusesResumeFlags(t *testing.T) {
	for _, bad := range []string{"-r", "--resume=x", "-c", "--continue", "--session-id", "--fork-session"} {
		f := newFixture(t)
		e := Ephemeral{Home: f.home, Launch: func(string, []string) (Process, error) {
			f.calls++
			return nil, errors.New("unreachable")
		}}
		_, err := e.Run([]string{"--model", "opus", bad})
		if err == nil || !strings.Contains(err.Error(), bad) || f.calls != 0 {
			t.Errorf("%s: err = %v, launches = %d", bad, err, f.calls)
		}
	}
}

func TestEphemeralPassesArgsAndExitCode(t *testing.T) {
	for _, code := range []int{0, 3, 143} { // 143 = killed by SIGTERM
		f := newFixture(t)
		var gotID string
		var gotArgs []string
		e := Ephemeral{Home: f.home, Ticks: f.ticks, Launch: func(sid string, args []string) (Process, error) {
			gotID, gotArgs = sid, args
			p := &fakeProcess{pid: 4242, done: make(chan int, 1)}
			p.done <- code
			return p, nil
		}}
		out, err := e.Run([]string{"--model", "opus"})
		if err != nil || out.ExitCode != code {
			t.Fatalf("code %d: out = %+v, err = %v", code, out, err)
		}
		if !uuidRE.MatchString(gotID) || strings.Join(gotArgs, " ") != "--model opus" {
			t.Fatalf("launched with %q %q", gotID, gotArgs)
		}
	}
}

func TestEphemeralLaunchFailureErasesNothing(t *testing.T) {
	f := newFixture(t)
	f.session("-old-proj", old)
	e := Ephemeral{Home: f.home, Launch: func(string, []string) (Process, error) {
		return nil, errors.New("claude is not installed (not found on PATH)")
	}}
	if _, err := e.Run(nil); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("err = %v", err)
	}
	f.intact("-old-proj", old)
}

func TestEphemeralHistoryKeepsOtherSessionsLines(t *testing.T) {
	f := newFixture(t)
	f.session("-old-proj", old)
	var sid string
	out := f.run(nil, 0, func(id string) {
		sid = id
		f.current(id)
		f.session("-p", id)
		// another session's prompt that merely mentions our id
		f.appendTo(`{"display":"what is `+id+`?","project":"/q","sessionId":"`+old+`"}`+"\n", "history.jsonl")
	})
	hist, _ := os.ReadFile(f.path("history.jsonl"))
	want := historyLine(old) +
		`{"display":"what is ` + sid + `?","project":"/q","sessionId":"` + old + `"}` + "\n"
	if string(hist) != want || len(out.EraseErrors) != 0 {
		t.Fatalf("history =\n%s\nwant\n%s\nerrors: %v", hist, want, out.EraseErrors)
	}
}

func TestEphemeralHistoryNeverMergesAHalfWrittenLine(t *testing.T) {
	f := newFixture(t)
	f.session("-old-proj", old)
	out := f.run(nil, 0, func(id string) {
		f.current(id)
		f.session("-p", id)
		f.appendTo(`{"display":"half`, "history.jsonl") // another claude, stuck mid-append
	})
	hist, _ := os.ReadFile(f.path("history.jsonl"))
	if string(hist) != historyLine(old) {
		t.Fatalf("history = %q", hist)
	}
	if len(out.EraseErrors) != 1 || !strings.Contains(out.EraseErrors[0].Error(), "was lost") {
		t.Fatalf("errors = %v", out.EraseErrors)
	}
}

func TestEphemeralLeavesASymlinkedHistoryAlone(t *testing.T) {
	f := newFixture(t)
	real := filepath.Join(t.TempDir(), "history.jsonl")
	var sid string
	f.run(nil, 0, func(id string) {
		sid = id
		f.current(id)
		if err := os.WriteFile(real, []byte(historyLine(id)), 0o644); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(real, f.path("history.jsonl")); err != nil {
			t.Error(err)
		}
	})
	if st, err := os.Lstat(f.path("history.jsonl")); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the symlink was replaced")
	}
	if data, _ := os.ReadFile(real); string(data) != historyLine(sid) {
		t.Fatalf("symlink target = %q", data)
	}
}

// skipIfRoot: root ignores permissions. Call it on the test goroutine, before f.run.
func skipIfRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
}

// chmod changes a mode until the test ends. Safe inside scripts (no Fatal).
func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Error(err)
		return
	}
	t.Cleanup(func() { os.Chmod(path, 0o700) })
}

func TestEphemeralReportsWhatItCouldNotErase(t *testing.T) {
	skipIfRoot(t)
	f := newFixture(t)
	var sid string
	out := f.run(nil, 0, func(id string) {
		sid = id
		f.current(id)
		f.session("-p", id)
		f.write("x", "session-env", id, "locked", "f")
		chmod(t, f.path("session-env", id, "locked"), 0o500)
	})
	if !erased(out, sid) || len(out.EraseErrors) != 1 || !strings.Contains(out.EraseErrors[0].Error(), sid) ||
		!strings.Contains(out.EraseErrors[0].Error(), "locked") {
		t.Fatalf("erase errors = %v", out.EraseErrors)
	}
	if f.exists("projects", "-p", sid+".jsonl") || f.exists("file-history", sid) {
		t.Error("one failure must not stop the rest of the erase")
	}
}

func TestEphemeralReportsAHistoryItCouldNotRewrite(t *testing.T) {
	skipIfRoot(t)
	f := newFixture(t)
	out := f.run(nil, 0, func(id string) {
		f.current(id)
		f.session("-p", id)
		chmod(t, f.home.Dir, 0o500) // no room for the rewritten history file
	})
	if len(out.EraseErrors) != 1 || !strings.Contains(out.EraseErrors[0].Error(), "prompt history") {
		t.Fatalf("erase errors = %v", out.EraseErrors)
	}
}

func TestEphemeralNeverErasesASymlinkedTranscript(t *testing.T) {
	f := newFixture(t)
	f.session("-old-proj", old)
	target := f.path("projects", "-old-proj", old+".jsonl")
	moved := filepath.Join(t.TempDir(), "kept.jsonl")
	if err := os.Rename(target, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, target); err != nil {
		t.Fatal(err)
	}
	out := f.run(nil, 0, func(string) {
		f.current(old) // /resume of the old, symlinked session
		f.poll()
	})
	if erased(out, old) {
		t.Fatalf("erased = %v", out.Erased)
	}
	f.intact("-old-proj", old)
}

func TestEphemeralWorksInASymlinkedProjectFolder(t *testing.T) {
	f := newFixture(t)
	real := t.TempDir()
	if err := os.MkdirAll(f.path("projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, f.path("projects", "-linked")); err != nil {
		t.Fatal(err)
	}
	var sid string
	out := f.run(nil, 0, func(id string) {
		sid = id
		f.current(id)
		f.session("-linked", id)
	})
	if !erased(out, sid) || len(out.EraseErrors) != 0 {
		t.Fatalf("outcome = %+v", out)
	}
	f.gone("-linked", sid)
	if st, err := os.Lstat(f.path("projects", "-linked")); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the symlinked project folder was removed")
	}
}

func TestEphemeralKeepsARenamedSessionItCannotRead(t *testing.T) {
	skipIfRoot(t)
	f := newFixture(t)
	var sid string
	out := f.run(nil, 0, func(id string) {
		sid = id
		f.current(id)
		f.session("-p", id, `{"type":"custom-title","customTitle":"keep me","sessionId":"`+id+`"}`)
		chmod(t, f.path("projects", "-p", id+".jsonl"), 0)
	})
	if erased(out, sid) || len(out.EraseErrors) != 1 || !strings.Contains(out.EraseErrors[0].Error(), "kept") {
		t.Fatalf("outcome = %+v", out)
	}
	f.intact("-p", sid)
}

func TestEphemeralRefusesToStartWhenItCannotListSessions(t *testing.T) {
	skipIfRoot(t)
	f := newFixture(t)
	f.session("-old-proj", old)
	chmod(t, f.path("projects", "-old-proj"), 0o300) // can enter, can't list
	_, err := f.ephemeral(0, func(string) {}).Run(nil)
	if err == nil || f.calls != 0 {
		t.Fatalf("err = %v, launches = %d", err, f.calls)
	}
}

func TestEphemeralLeavesOtherFoldersInAProjectAlone(t *testing.T) {
	f := newFixture(t)
	f.write("x", "projects", "-p", "notes.txt")
	if err := os.MkdirAll(f.path("projects", "-p", "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	var sid string
	f.run(nil, 0, func(id string) {
		sid = id
		f.current(id)
		f.session("-p", id)
	})
	f.gone("-p", sid)
	if !f.exists("projects", "-p", "memory") {
		t.Fatal("an empty memory/ folder was removed")
	}
}

func TestEphemeralReportsSessionsItCouldNotAttribute(t *testing.T) {
	f := newFixture(t)
	var first string
	out := f.run(nil, 0, func(id string) {
		first = id
		f.current(id)
		f.session("-p", id)
		f.poll()
		// two /clears within one check: the first is never seen as current,
		// so all that's left of it is its transcript
		f.session("-p", second)
		f.current(third)
		f.session("-p", third)
		f.poll()
	})
	if !erased(out, first) || !erased(out, third) || erased(out, second) {
		t.Fatalf("erased = %v", out.Erased)
	}
	if len(out.Unclaimed) != 1 || out.Unclaimed[0] != second {
		t.Fatalf("unclaimed = %v", out.Unclaimed)
	}
	f.intact("-p", second)
}

func TestEphemeralRunsEndingTogetherBothCleanHistory(t *testing.T) {
	for i := 0; i < 20; i++ {
		dir := t.TempDir()
		a, b := newFixtureAt(t, dir), newFixtureAt(t, dir)
		b.pid = 4343
		var setup sync.Mutex // the fixtures' history appends aren't atomic
		var ready sync.WaitGroup
		ready.Add(2)
		start := make(chan struct{})
		var ids [2]string
		var outs [2]Outcome
		var wg sync.WaitGroup
		for n, f := range []*fixture{a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out, err := f.ephemeral(0, func(id string) {
					ids[n] = id
					setup.Lock()
					f.current(id)
					f.session(fmt.Sprintf("-p%d", n), id)
					setup.Unlock()
					ready.Done()
					<-start // both quit at the same moment
				}).Run(nil)
				if err != nil {
					t.Error(err)
				}
				outs[n] = out
			}()
		}
		ready.Wait()
		close(start)
		wg.Wait()
		for n, f := range []*fixture{a, b} {
			if len(outs[n].EraseErrors) != 0 {
				t.Fatalf("run %d: %v", n, outs[n].EraseErrors)
			}
			f.gone(fmt.Sprintf("-p%d", n), ids[n])
		}
	}
}

func TestEphemeralPassesOnWhatFollowsDoubleDash(t *testing.T) {
	f := newFixture(t)
	f.run([]string{"--", "-c"}, 0, func(string) {}) // a prompt that happens to be "-c"
	if f.calls != 1 {
		t.Fatal("arguments after -- were refused")
	}
}
