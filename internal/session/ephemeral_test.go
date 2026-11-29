package session

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The rules every agent's ephemeral run shares, tested once per agent with
// fake mechanics: an in-memory set of sessions in place of the disk. Each
// agent's real mechanics are tested in claude_test.go and codex_test.go.

// fakeAgent stands in for an agent's mechanics. Its sessions are what's on
// "disk"; the fake process's script changes them while it "runs".
type fakeAgent struct {
	sessions  map[string]bool
	current   string            // the id the process is on, for agents that can tell
	names     map[string]string // names the user gave
	failErase map[string]bool
	listErr   error
	erased    []string // what erase was asked to remove
	starts    int
	next      int
}

// shape is one agent's real configuration: its guard and optional steps.
type shape struct {
	agent              string
	noSave             bool
	reopen             map[string]bool
	follows, keepsName bool
}

var shapes = []shape{
	{agent: "claude", reopen: claudeResumeFlags, follows: true, keepsName: true},
	{agent: "codex", reopen: codexResumeFlags},
	{agent: "pi", noSave: true},
}

func (f *fakeAgent) cleanup(s shape) cleanup {
	c := cleanup{
		agent:  s.agent,
		noSave: s.noSave,
		reopen: s.reopen,
		start: func(args []string) (string, []string, error) {
			f.next++
			sid := fmt.Sprintf("new-%d", f.next)
			return sid, append([]string{s.agent, sid}, args...), nil
		},
		sessions: func() (map[string]bool, error) {
			if f.listErr != nil {
				return nil, f.listErr
			}
			return clone(f.sessions), nil
		},
		nearby: func(map[string]bool) []string {
			var ids []string
			for id := range f.sessions {
				ids = append(ids, id)
			}
			return ids
		},
		erase: func(ids []string) (map[string]bool, []error) {
			f.erased = append(f.erased, ids...)
			failed := map[string]bool{}
			var errs []error
			for _, id := range ids {
				if f.failErase[id] {
					failed[id] = true
					errs = append(errs, fmt.Errorf("session %s: busy", id))
				} else {
					delete(f.sessions, id)
				}
			}
			return failed, errs
		},
	}
	if s.follows {
		c.current = func(int) string { return f.current }
	}
	if s.keepsName {
		c.renamed = func(sid string) (string, error) { return f.names[sid], nil }
	}
	return c
}

func clone(m map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func newFakeAgent(existing ...string) *fakeAgent {
	f := &fakeAgent{sessions: map[string]bool{}, names: map[string]string{}, failErase: map[string]bool{}}
	for _, id := range existing {
		f.sessions[id] = true
	}
	return f
}

// run runs an ephemeral session whose fake process runs script with the argv
// it was given (the fresh session id is argv[1]) and exits with code.
func (f *fakeAgent) run(t *testing.T, s shape, args []string, code int, script func(argv []string)) (Outcome, error) {
	t.Helper()
	return f.cleanup(s).run(args, func(argv []string) (Process, error) {
		f.starts++
		if script != nil {
			script(argv)
		}
		return doneProcess(code), nil
	}, nil)
}

// session is what the fake process does on start: its fresh session appears,
// and is the current one.
func (f *fakeAgent) session(argv []string) {
	f.sessions[argv[1]] = true
	f.current = argv[1]
}

func eachShape(t *testing.T, test func(t *testing.T, s shape)) {
	for _, s := range shapes {
		t.Run(s.agent, func(t *testing.T) { test(t, s) })
	}
}

func eachErasingShape(t *testing.T, test func(t *testing.T, s shape)) {
	eachShape(t, func(t *testing.T, s shape) {
		if s.noSave {
			t.Skip("native no-save: nothing to erase")
		}
		test(t, s)
	})
}

func TestEphemeralRefusesTheAgentsReopenFlags(t *testing.T) {
	t.Parallel()
	eachShape(t, func(t *testing.T, s shape) {
		for flag := range s.reopen {
			for _, arg := range []string{flag, flag + "=x"} {
				f := newFakeAgent()
				_, err := f.run(t, s, []string{"--model", "o", arg}, 0, nil)
				if err == nil || !strings.Contains(err.Error(), arg) || f.starts != 0 || f.next != 0 {
					t.Errorf("%s: err = %v, starts = %d", arg, err, f.starts)
				}
			}
		}
	})
}

func TestEphemeralPassesOnWhatFollowsDoubleDash(t *testing.T) {
	t.Parallel()
	eachShape(t, func(t *testing.T, s shape) {
		for flag := range s.reopen {
			f := newFakeAgent()
			if _, err := f.run(t, s, []string{"--", flag}, 0, f.session); err != nil || f.starts != 1 {
				t.Errorf("a prompt %q after -- was refused: %v", flag, err)
			}
		}
	})
}

func TestEphemeralPassesArgsAndExitCode(t *testing.T) {
	t.Parallel()
	eachShape(t, func(t *testing.T, s shape) {
		for _, code := range []int{0, 3, 143} { // 143 = killed by SIGTERM
			f := newFakeAgent()
			var argv []string
			out, err := f.run(t, s, []string{"--model", "o"}, code, func(a []string) { argv = a; f.session(a) })
			if err != nil || out.ExitCode != code {
				t.Fatalf("code %d: out = %+v, err = %v", code, out, err)
			}
			if !slices.Equal(argv[2:], []string{"--model", "o"}) {
				t.Fatalf("ran %q", argv)
			}
		}
	})
}

func TestEphemeralErasesItsSessionAndNothingThatExisted(t *testing.T) {
	t.Parallel()
	eachErasingShape(t, func(t *testing.T, s shape) {
		f := newFakeAgent("old")
		out, err := f.run(t, s, nil, 0, f.session)
		if err != nil || !slices.Equal(out.Erased, []string{"new-1"}) || !slices.Equal(f.erased, []string{"new-1"}) {
			t.Fatalf("out = %+v, erased = %v, err = %v", out, f.erased, err)
		}
		if !f.sessions["old"] || f.sessions["new-1"] {
			t.Fatalf("sessions after = %v", f.sessions)
		}
	})
}

func TestEphemeralNeverErasesASessionReopenedFromInside(t *testing.T) {
	t.Parallel()
	eachErasingShape(t, func(t *testing.T, s shape) {
		f := newFakeAgent("old")
		out, _ := f.run(t, s, nil, 0, func(argv []string) {
			f.session(argv)
			f.current = "old" // /resume of an older session
		})
		if slices.Contains(f.erased, "old") || slices.Contains(out.Unclaimed, "old") || !f.sessions["old"] {
			t.Fatalf("out = %+v, erased = %v", out, f.erased)
		}
	})
}

func TestEphemeralLeavesUnattributedSessionsAlone(t *testing.T) {
	t.Parallel()
	eachErasingShape(t, func(t *testing.T, s shape) {
		f := newFakeAgent("old")
		out, _ := f.run(t, s, nil, 0, func(argv []string) {
			f.session(argv)
			f.sessions["stranger"] = true // another process, or a /new it couldn't see
		})
		if !slices.Equal(out.Unclaimed, []string{"stranger"}) || slices.Contains(f.erased, "stranger") {
			t.Fatalf("out = %+v, erased = %v", out, f.erased)
		}
	})
}

func TestEphemeralFollowsANewSessionOnlyWhenTheAgentCanTell(t *testing.T) {
	t.Parallel()
	eachErasingShape(t, func(t *testing.T, s shape) {
		f := newFakeAgent()
		out, _ := f.run(t, s, nil, 0, func(argv []string) {
			f.session(argv)
			f.current = "cleared" // /clear or /new
			f.sessions["cleared"] = true
		})
		// an agent that can tell has it erased; one that can't reports it
		if s.follows != slices.Contains(out.Erased, "cleared") || s.follows == slices.Contains(out.Unclaimed, "cleared") {
			t.Fatalf("follows = %v, out = %+v", s.follows, out)
		}
	})
}

func TestEphemeralKeepsANamedSessionOnlyWhereANameMeansKeep(t *testing.T) {
	t.Parallel()
	eachErasingShape(t, func(t *testing.T, s shape) {
		f := newFakeAgent()
		f.names["new-1"] = "keep me"
		out, _ := f.run(t, s, nil, 0, f.session)
		kept := slices.Equal(out.Kept, []KeptSession{{"new-1", "keep me"}})
		if kept != s.keepsName || kept == slices.Contains(f.erased, "new-1") {
			t.Fatalf("keepsName = %v, out = %+v, erased = %v", s.keepsName, out, f.erased)
		}
	})
}

func TestEphemeralFailedEraseFailsTheRun(t *testing.T) {
	t.Parallel()
	eachErasingShape(t, func(t *testing.T, s shape) {
		for _, code := range []int{0, 3} {
			f := newFakeAgent()
			f.failErase["new-1"] = true
			out, err := f.run(t, s, nil, code, f.session)
			want := code
			if want == 0 {
				want = 1
			}
			if err != nil || out.ExitCode != want || len(out.EraseErrors) != 1 || out.Erased != nil {
				t.Fatalf("code %d: out = %+v, err = %v", code, out, err)
			}
		}
	})
}

func TestEphemeralRefusesToStartWhenItCannotListSessions(t *testing.T) {
	t.Parallel()
	eachErasingShape(t, func(t *testing.T, s shape) {
		f := newFakeAgent("old")
		f.listErr = errors.New("permission denied")
		if _, err := f.run(t, s, nil, 0, f.session); err == nil || f.starts != 0 || f.next != 0 {
			t.Fatalf("err = %v, starts = %d", err, f.starts)
		}
	})
}

func TestEphemeralLaunchFailureErasesOnlyTheFreshSession(t *testing.T) {
	t.Parallel()
	eachShape(t, func(t *testing.T, s shape) {
		f := newFakeAgent("old")
		_, err := f.cleanup(s).run(nil, func([]string) (Process, error) {
			return nil, NotInstalled(s.agent)
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "not installed") {
			t.Fatalf("err = %v", err)
		}
		if !f.sessions["old"] || slices.Contains(f.erased, "old") {
			t.Fatalf("erased = %v", f.erased)
		}
		if want := !s.noSave; want != slices.Equal(f.erased, []string{"new-1"}) {
			t.Fatalf("noSave = %v, erased = %v", s.noSave, f.erased)
		}
	})
}

func TestEphemeralNoSaveAgentIsJustRun(t *testing.T) {
	t.Parallel()
	f := newFakeAgent("old")
	f.listErr = errors.New("never listed")
	out, err := f.run(t, shapes[2], []string{"--resume", "x"}, 5, nil)
	if err != nil || out.ExitCode != 5 || f.erased != nil || out.Erased != nil {
		t.Fatalf("out = %+v, erased = %v, err = %v", out, f.erased, err)
	}
}
