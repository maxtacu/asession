// Command asession browses, reopens and deletes coding-agent sessions
// (Claude Code, pi and Codex), or starts an ephemeral one that is erased when it ends.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/maxtacu/asession/internal/session"
	"github.com/maxtacu/asession/internal/tui"
)

const usage = `Browse, reopen and delete coding-agent sessions (Claude Code, pi and Codex),
or start an ephemeral one that is erased when it ends.

Usage:
  asession                # all projects, every agent
  asession --claude       # only Claude Code sessions
  asession --pi           # only pi sessions
  asession --codex        # only Codex sessions (uncompressed ones)
  asession .              # only the current directory's project
  asession myapp          # only projects matching "myapp"
  asession --purge ...    # d deletes permanently instead of trashing
  asession --restore      # list/restore previously trashed sessions

  asession claude [ARGS]  # ephemeral Claude Code session, erased on exit
  asession pi [ARGS]      # ephemeral pi session (pi --no-session)
  asession codex [ARGS]   # ephemeral Codex session, deleted on exit

ARGS after claude/pi/codex go to the agent unchanged.

--claude / --pi / --codex combine with everything else, including --restore.

In the picker: Enter opens the highlighted session, Space selects, d deletes
the selection (or the highlighted session) after a y/n prompt, r renames,
n starts a new session, / searches, Esc goes back or quits.`

func die(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func main() {
	argv := os.Args[1:]
	// before anything changes directory: a relative config dir is taken against it
	all := session.NewAgents(session.DefaultDirs())

	if len(argv) > 0 {
		if a := all.Lookup(argv[0]); a != nil {
			runEphemeral(a, argv[1:])
			return
		}
	}
	if slices.Contains(argv, "-h") || slices.Contains(argv, "--help") {
		fmt.Println(usage)
		return
	}

	known := []string{"--purge", "--restore"}
	for _, a := range all {
		known = append(known, "--"+a.Name)
	}
	var unknown []string
	for _, a := range argv {
		if strings.HasPrefix(a, "-") && !slices.Contains(known, a) {
			unknown = append(unknown, a)
		}
	}
	if len(unknown) > 0 {
		die("Unknown option: %s  (try --help)", strings.Join(unknown, " "))
	}

	// no agent flag -> every agent
	var agents session.Agents
	for _, a := range all {
		if slices.Contains(argv, "--"+a.Name) {
			agents = append(agents, a)
		}
	}
	if len(agents) == 0 {
		agents = all
	}

	if slices.Contains(argv, "--restore") {
		restore(agents)
		return
	}

	var filters []string
	for _, a := range argv {
		switch {
		case strings.HasPrefix(a, "-"):
		case a == ".":
			cwd := physicalCwd()
			for _, ag := range agents {
				filters = append(filters, ag.Slug(cwd))
			}
		default:
			filters = append(filters, a)
		}
	}
	browse(agents, filters, slices.Contains(argv, "--purge"))
}

// physicalCwd is the working directory with symlinks resolved, as the agents record it.
func physicalCwd() string {
	cwd, err := os.Getwd()
	if err != nil {
		die("cannot read the current directory: %v", err)
	}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		return real
	}
	return cwd
}

func roots(agents []*session.Agent, trash bool) string {
	var out []string
	for _, a := range agents {
		if trash {
			out = append(out, a.Trash)
		} else {
			out = append(out, a.Root)
		}
	}
	return strings.Join(out, ", ")
}

func browse(agents []*session.Agent, filters []string, purge bool) {
	groups := session.DefaultGroups()
	load := func() []tui.Item {
		found := session.List(agents, filters)
		names, _ := groups.Load() // unreadable: shown ungrouped; g reports the error
		for i := range found {
			found[i].Group = names[session.GroupKey(found[i].Agent, found[i].Path)]
		}
		now := time.Now()
		strip := session.CommonDepth(session.Projects(found))
		items := make([]tui.Item, len(found))
		for i, s := range found {
			items[i] = tui.Item{Agent: s.Agent, Path: s.Path, Label: session.Row(s, now, strip), Working: s.Working, Group: s.Group}
		}
		return items
	}
	items := load()
	if len(items) == 0 {
		die("No sessions found under %s", roots(agents, false))
	}
	res, err := tui.Run(tui.Config{Purge: purge, Load: load, Groups: groups, Agents: agents}, items)
	if err != nil {
		die("asession: %v", err)
	}
	if res.Open != nil {
		openSession(res.Open.Agent, res.Open.Path)
	}
	if n := res.New; n != nil {
		if err := os.Chdir(n.Dir); err != nil {
			die("cannot start in %s: %v", n.Dir, err)
		}
		cmd, err := n.Agent.NewCommand(n.Dir, n.Name)
		if err != nil {
			die("cannot start %s: %v", n.Agent.Name, err)
		}
		execAgent(cmd)
	}
}

func restore(agents []*session.Agent) {
	trashed := session.ListTrash(agents)
	if len(trashed) == 0 {
		die("Nothing in %s", roots(agents, true))
	}
	var projects []string
	for _, t := range trashed {
		projects = append(projects, t.Project)
	}
	strip := session.CommonDepth(projects)
	items := make([]tui.Item, len(trashed))
	for i, t := range trashed {
		items[i] = tui.Item{Agent: t.Agent, Path: t.Path, Label: session.TrashRow(t, strip)}
	}
	res, err := tui.Run(tui.Config{Restore: true}, items)
	if err != nil {
		die("asession: %v", err)
	}
	for _, it := range res.Restore {
		dest, err := session.Restore(session.Target{Agent: it.Agent, Path: it.Path})
		if err != nil {
			die("cannot restore %s: %v", it.Path, err)
		}
		fmt.Println("restored " + dest)
	}
}

// openSession replaces this process with the agent, resuming the session
// from the directory it ran in.
func openSession(a *session.Agent, path string) {
	cmd := a.ResumeCommand(path)
	cwd := session.Cwd(path)
	if cwd == "" {
		fmt.Println("note: session has no recorded project directory; opening from the current directory")
	} else if err := os.Chdir(cwd); err != nil {
		fmt.Printf("note: %v; opening from the current directory\n", err)
	}
	execAgent(cmd)
}

func execAgent(cmd []string) {
	bin, err := exec.LookPath(cmd[0])
	if err != nil {
		die("%v", session.NotInstalled(cmd[0]))
	}
	if err := syscall.Exec(bin, cmd, os.Environ()); err != nil {
		die("cannot start %s: %v", cmd[0], err)
	}
}

func runEphemeral(a *session.Agent, args []string) {
	out, err := a.RunEphemeral(args, start)
	if err != nil {
		die("%v", err)
	}
	for _, k := range out.Kept {
		fmt.Printf("asession: kept renamed session \"%s\" (%s)\n", k.Name, strings.Join(a.ResumeByID(k.ID), " "))
	}
	if len(out.EraseErrors) > 0 {
		fmt.Fprintln(os.Stderr, "asession: could not erase everything this session left behind:")
		for _, err := range out.EraseErrors {
			fmt.Fprintf(os.Stderr, "  %v\n", err)
		}
	}
	if len(out.Unclaimed) > 0 {
		fmt.Fprintln(os.Stderr, "asession: these sessions appeared in the same project during the run and were left alone,")
		fmt.Fprintf(os.Stderr, "because asession couldn't tell whether this run started them (/clear, /new) or another %s did:\n", a.Name)
		for _, id := range out.Unclaimed {
			fmt.Fprintf(os.Stderr, "  %s\n", strings.Join(a.ResumeByID(id), " "))
		}
	}
	os.Exit(out.ExitCode)
}

// agentProcess is a real agent, sharing our terminal.
type agentProcess struct {
	cmd  *exec.Cmd
	done chan int
}

func (p *agentProcess) Pid() int         { return p.cmd.Process.Pid }
func (p *agentProcess) Done() <-chan int { return p.done }

// start is the production session.Starter.
func start(argv []string) (session.Process, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// The agent shares our terminal: Ctrl-C and Ctrl-\ are for it, and a closed
	// terminal or kill must still let us clean up after it exits. Catch them
	// before starting it, so there is no moment where one of them kills us
	// first. (Notify, unlike Ignore, is not inherited: the agent keeps the defaults.)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP, syscall.SIGTERM)
	if err := cmd.Start(); err != nil {
		signal.Stop(sigs)
		if _, lookErr := exec.LookPath(argv[0]); lookErr != nil {
			return nil, session.NotInstalled(argv[0])
		}
		return nil, fmt.Errorf("cannot start %s: %v", argv[0], err)
	}
	// Never Stop: the cleanup after the agent exits must not be cut short either.
	// SIGINT, SIGQUIT and SIGHUP from the terminal already reach the agent (same
	// process group), so they are only swallowed here; forwarding them would
	// deliver each one twice (and Claude quits on a second Ctrl-C). A kill aimed
	// at asession itself should be SIGTERM, which is passed on.
	go func() {
		for s := range sigs {
			if s == syscall.SIGTERM {
				_ = cmd.Process.Signal(syscall.SIGTERM)
			}
		}
	}()
	p := &agentProcess{cmd: cmd, done: make(chan int, 1)}
	go func() {
		_ = cmd.Wait() // any failure shows as a missing ProcessState
		p.done <- exitCode(cmd.ProcessState)
	}()
	return p, nil
}

// exitCode is a finished process's exit status, shell style: 128+signal if a
// signal killed it, 1 if it can't be told.
func exitCode(state *os.ProcessState) int {
	if state == nil {
		return 1 // Wait failed before the process could be reaped
	}
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return state.ExitCode()
}
