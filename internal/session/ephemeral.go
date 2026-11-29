package session

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Process is a running agent, as an ephemeral run sees it.
type Process interface {
	Pid() int
	// Done receives the exit code once the process has ended (128+signal if it was killed).
	Done() <-chan int
}

// Starter runs argv as a child that shares the terminal.
type Starter func(argv []string) (Process, error)

// KeptSession is a session the user named during the run, so it was not erased.
type KeptSession struct{ ID, Name string }

// Outcome is what happened during an ephemeral run.
type Outcome struct {
	// ExitCode is the agent's, or 1 if it exited with 0 but something it left
	// behind could not be erased.
	ExitCode int
	Kept     []KeptSession // sorted by id
	Erased   []string      // sorted: the sessions that were erased completely
	// EraseErrors lists what could not be removed, or was kept because it could
	// not be checked; those traces are still on disk.
	EraseErrors []error
	// Unclaimed lists sessions that appeared next to this run's own during the
	// run but could not be attributed to it (a /clear or /new it couldn't see,
	// or another process of the same agent). They are left alone; the user may
	// want to look at them.
	Unclaimed []string // sorted
}

// cleanup is what one agent supplies to an ephemeral run: the mechanics of
// starting a fresh session and erasing sessions. The rules are run's.
type cleanup struct {
	agent string // its command name, for messages

	// noSave: the agent has a native mode that writes no session, so there is
	// nothing to track or erase. Only start is used.
	noSave bool

	// reopen lists the options that would point the agent at an existing
	// session, which would then be erased.
	reopen map[string]bool
	// start prepares a fresh session and returns its id and the argv that
	// runs it. A session it may have created is erased even if argv fails.
	start func(args []string) (sid string, argv []string, err error)
	// sessions is the set of session ids that exist right now; never erased
	// if they existed before the launch.
	sessions func() (map[string]bool, error)
	// nearby lists the sessions next to ours (same project or directory),
	// where a session the run couldn't attribute would show up.
	nearby func(ours map[string]bool) []string
	// erase removes the sessions for good and returns the ids it could not
	// fully remove, and why.
	erase func(ids []string) (failed map[string]bool, errs []error)

	// current, if set, is the session id the agent's process is on now
	// (it changes on /clear), or "".
	current func(pid int) string
	// renamed, if set, is the name the user gave a session during the run,
	// or "": a named session is kept. An error keeps it too.
	renamed func(sid string) (string, error)
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// run starts a fresh session of the agent, waits for the agent to exit and
// erases every session it created, except the ones the user named (where the
// agent supports that). A session that existed before the launch is never
// erased, so reopening an older one from inside is safe.
//
// It refuses arguments that would reopen an existing session, and refuses to
// launch if it can't list the sessions that already exist. ticks paces the
// checks for a new session id while the agent runs; nil = every 200ms.
func (c cleanup) run(args []string, start Starter, ticks <-chan time.Time) (Outcome, error) {
	if err := c.checkArgs(args); err != nil {
		return Outcome{}, err
	}
	if c.noSave {
		_, argv, err := c.start(args)
		if err != nil {
			return Outcome{}, err
		}
		p, err := start(argv)
		if err != nil {
			return Outcome{}, err
		}
		return Outcome{ExitCode: <-p.Done()}, nil
	}

	existing, err := c.sessions()
	if err != nil {
		return Outcome{}, fmt.Errorf("can't tell which %s sessions already exist, so none was started: %w", c.agent, err)
	}
	first, argv, err := c.start(args)
	if err != nil {
		return Outcome{}, err
	}
	ids := map[string]bool{first: true} // ours
	foreign := map[string]bool{}        // reopened from inside: never ours

	proc, err := start(argv)
	if err != nil {
		_, errs := c.erase([]string{first})
		return Outcome{EraseErrors: errs}, err
	}
	code := c.follow(proc, existing, ids, foreign, ticks)

	out := Outcome{ExitCode: code}
	near := c.nearby(ids) // before erasing: it may find them through our own sessions
	var doomed []string
	for sid := range ids {
		if c.renamed == nil {
			doomed = append(doomed, sid)
			continue
		}
		name, err := c.renamed(sid)
		switch {
		case err != nil:
			out.EraseErrors = append(out.EraseErrors,
				fmt.Errorf("session %s: kept, because whether it was renamed can't be read: %w", sid, err))
		case name != "":
			out.Kept = append(out.Kept, KeptSession{sid, name})
		default:
			doomed = append(doomed, sid)
		}
	}
	sort.Slice(out.Kept, func(i, j int) bool { return out.Kept[i].ID < out.Kept[j].ID })
	sort.Strings(doomed)
	failed, errs := c.erase(doomed)
	for _, sid := range doomed {
		if !failed[sid] {
			out.Erased = append(out.Erased, sid)
		}
	}
	out.EraseErrors = append(out.EraseErrors, errs...)

	seen := map[string]bool{}
	for _, id := range near {
		if !existing[id] && !ids[id] && !foreign[id] && !seen[id] {
			seen[id] = true
			out.Unclaimed = append(out.Unclaimed, id)
		}
	}
	sort.Strings(out.Unclaimed)

	if out.ExitCode == 0 && len(out.EraseErrors) > 0 {
		out.ExitCode = 1
	}
	return out, nil
}

// follow waits for the agent to exit, adding to ids every new session id it
// switches to (when the agent can tell), and returns its exit code. An id it
// switches to that existed before is foreign: reopened, never ours.
func (c cleanup) follow(proc Process, existing, ids, foreign map[string]bool, ticks <-chan time.Time) int {
	if c.current == nil {
		return <-proc.Done()
	}
	if ticks == nil {
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		ticks = t.C
	}
	known := existing // sessions as of the previous check
	for {
		// List before reading the current id: an agent records a new id before
		// it writes that session, so a session listed here can only be ours if
		// this same check, or an earlier one, already saw its id.
		// A listing that fails leaves this check out rather than guess.
		if listed, err := c.sessions(); err == nil {
			if sid := c.current(proc.Pid()); sid != "" && !ids[sid] && !foreign[sid] {
				if known[sid] || existing[sid] {
					foreign[sid] = true
				} else {
					ids[sid] = true
				}
			}
			known = listed
		}
		select {
		case code := <-proc.Done():
			return code
		case <-ticks:
		}
	}
}

func (c cleanup) checkArgs(args []string) error {
	var bad []string
	for _, a := range args {
		if a == "--" {
			break // what follows is the prompt, not options
		}
		if c.reopen[strings.SplitN(a, "=", 2)[0]] {
			bad = append(bad, a)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("asession %s starts a fresh session; %s would reopen an existing one,\n"+
			"which would then be erased. Use plain `%s` for that.", c.agent, strings.Join(bad, " "), c.agent)
	}
	return nil
}
