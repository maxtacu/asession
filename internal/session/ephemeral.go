package session

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// ClaudeHome is where Claude Code keeps its data ($CLAUDE_CONFIG_DIR or ~/.claude).
type ClaudeHome struct{ Dir string }

// DefaultClaudeHome is the Claude config directory this process sees.
func DefaultClaudeHome() ClaudeHome { return ClaudeHome{Dir: ClaudeDir} }

func (h ClaudeHome) projects() string { return filepath.Join(h.Dir, "projects") }

// Process is a running agent, as Ephemeral.Run sees it.
type Process interface {
	Pid() int
	// Done receives the exit code once the process has ended (128+signal if it was killed).
	Done() <-chan int
}

// Starter runs argv as a child that shares the terminal.
type Starter func(argv []string) (Process, error)

// Launcher starts `claude --session-id <sessionID> args...`.
type Launcher func(sessionID string, args []string) (Process, error)

// claudeEphemeral is the claude agent's ephemeral run: Claude has no mode that
// saves nothing, so run it and erase what it leaves behind.
func claudeEphemeral(_ *Agent, args []string, start Starter) (Outcome, error) {
	launch := func(sid string, args []string) (Process, error) {
		return start(append([]string{"claude", "--session-id", sid}, args...))
	}
	return Ephemeral{Home: DefaultClaudeHome(), Launch: launch}.Run(args)
}

// runToEnd runs argv and waits for it, for agents with a native no-save mode.
func runToEnd(start Starter, argv []string) (Outcome, error) {
	p, err := start(argv)
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{ExitCode: <-p.Done()}, nil
}

// Ephemeral runs a Claude session that is erased when it ends.
type Ephemeral struct {
	Home   ClaudeHome
	Launch Launcher
	// Ticks paces the checks for a new session id (/clear) while Claude runs;
	// nil = every 200ms. Claude deletes its record of the id when it exits, so a
	// /clear in the last tick before quitting is missed: see Outcome.Unclaimed.
	Ticks <-chan time.Time
}

// KeptSession is a session the user named with /rename, so it was not erased.
type KeptSession struct{ ID, Name string }

// Outcome is what happened during an ephemeral run.
type Outcome struct {
	ExitCode int
	Kept     []KeptSession // sorted by id
	Erased   []string      // sorted: the sessions it set out to erase
	// EraseErrors lists what could not be removed, or was kept because it could
	// not be checked; those traces are still on disk.
	EraseErrors []error
	// Unclaimed lists sessions that appeared next to this run's own during the
	// run but could not be attributed to it (a /clear that came too late or too
	// fast to see, or another claude working in the same project). They are
	// left alone; the user may want to look at them.
	Unclaimed []string // sorted
}

// claudeResumeFlags would point Claude at an existing (persistent) session, which we'd then erase.
var claudeResumeFlags = map[string]bool{
	"-r": true, "--resume": true, "-c": true, "--continue": true, "--session-id": true, "--fork-session": true,
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Run starts a fresh Claude session, waits for it to end and erases every
// session it created, except the ones the user renamed. A session whose
// transcript existed before this Claude started it is never erased, so
// /resume-ing an older one is safe.
//
// It refuses arguments that would reopen an existing session, and refuses to
// launch if it can't list the sessions that already exist.
func (e Ephemeral) Run(args []string) (Outcome, error) {
	if err := checkEphemeralArgs(args); err != nil {
		return Outcome{}, err
	}
	existing, err := e.Home.sessionIDs()
	if err != nil {
		return Outcome{}, fmt.Errorf("can't tell which Claude sessions already exist, so none was started: %w", err)
	}
	// Only sessions whose transcript appeared while this Claude ran are ours.
	known := existing // transcripts as of the previous check
	first := newUUID()
	ids := map[string]bool{first: true} // ours
	foreign := map[string]bool{}        // resumed from inside: never ours

	proc, err := e.Launch(first, args)
	if err != nil {
		return Outcome{}, err
	}
	ticks := e.Ticks
	if ticks == nil {
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		ticks = t.C
	}
	// /clear switches to a new session id; Claude records the current one per process
	var code int
	for running := true; running; {
		// List before reading the current id: Claude records a new id before it
		// writes that session's transcript, so a transcript listed here can only
		// be ours if this same check, or an earlier one, already saw its id.
		// A listing that fails leaves this check out rather than guess.
		if listed, err := e.Home.sessionIDs(); err == nil {
			if sid := e.Home.currentSession(proc.Pid()); sid != "" && !ids[sid] && !foreign[sid] {
				if known[sid] || existing[sid] {
					foreign[sid] = true
				} else {
					ids[sid] = true
				}
			}
			known = listed
		}
		select {
		case code = <-proc.Done():
			running = false
		case <-ticks:
		}
	}

	out := Outcome{ExitCode: code}
	ourDirs := map[string]bool{} // project folders our transcripts are in
	for sid := range ids {
		files, _ := e.Home.transcriptsOf(sid)
		for _, f := range files {
			ourDirs[filepath.Dir(f)] = true
		}
		// a session you named with /rename is one you meant to keep
		name, err := e.Home.customName(sid)
		switch {
		case err != nil:
			out.EraseErrors = append(out.EraseErrors,
				fmt.Errorf("session %s: kept, because whether it was renamed can't be read: %w", sid, err))
		case name != "":
			out.Kept = append(out.Kept, KeptSession{sid, name})
		default:
			out.Erased = append(out.Erased, sid)
		}
	}
	sort.Slice(out.Kept, func(i, j int) bool { return out.Kept[i].ID < out.Kept[j].ID })
	sort.Strings(out.Erased)
	out.EraseErrors = append(out.EraseErrors, e.Home.erase(out.Erased)...)
	out.Unclaimed = e.Home.unclaimed(ourDirs, existing, ids, foreign)
	return out, nil
}

func checkEphemeralArgs(args []string) error {
	var bad []string
	for _, a := range args {
		if a == "--" {
			break // what follows is the prompt, not options
		}
		if claudeResumeFlags[strings.SplitN(a, "=", 2)[0]] {
			bad = append(bad, a)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("asession claude starts a fresh session; %s would reopen an existing one,\n"+
			"which would then be erased. Use plain `claude` for that.", strings.Join(bad, " "))
	}
	return nil
}

// projectDirs lists the project folders, following symlinked ones. It reads
// the directory rather than globbing, so a config dir containing *, ? or [ works.
// A missing projects/ is not an error.
func (h ClaudeHome) projectDirs() ([]string, error) {
	entries, err := os.ReadDir(h.projects())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []string
	for _, e := range entries {
		p := filepath.Join(h.projects(), e.Name())
		if e.IsDir() {
			out = append(out, p)
		} else if e.Type()&fs.ModeSymlink != 0 {
			if st, serr := os.Stat(p); serr == nil && st.IsDir() {
				out = append(out, p)
			}
		}
	}
	return out, err
}

// transcriptsOf finds the transcripts of a session id: regular files, plus
// anything else by that name (a symlink, say), which is never ours to erase.
func (h ClaudeHome) transcriptsOf(sid string) (files, other []string) {
	dirs, _ := h.projectDirs()
	for _, d := range dirs {
		p := filepath.Join(d, sid+".jsonl")
		if st, err := os.Lstat(p); err == nil {
			if st.Mode().IsRegular() {
				files = append(files, p)
			} else {
				other = append(other, p)
			}
		}
	}
	return files, other
}

// sessionIDs is the set of session ids that have a transcript right now. Any
// entry named <id>.jsonl counts, symlinks included, so that nothing that looks
// like an existing session is ever taken for a new one.
func (h ClaudeHome) sessionIDs() (map[string]bool, error) {
	dirs, err := h.projectDirs()
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil && !errors.Is(err, fs.ErrNotExist) { // a folder removed meanwhile is fine
			return nil, err
		}
		for _, e := range entries {
			if name := e.Name(); !e.IsDir() && strings.HasSuffix(name, ".jsonl") {
				ids[strings.TrimSuffix(name, ".jsonl")] = true
			}
		}
	}
	return ids, nil
}

// unclaimed lists sessions in our project folders that are neither ours, nor
// from before the launch, nor known to be another claude's.
func (h ClaudeHome) unclaimed(ourDirs, existing, ours, foreign map[string]bool) []string {
	var out []string
	for d := range ourDirs {
		entries, _ := os.ReadDir(d)
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			if id := strings.TrimSuffix(name, ".jsonl"); !existing[id] && !ours[id] && !foreign[id] {
				out = append(out, id)
			}
		}
	}
	sort.Strings(out)
	return out
}

// currentSession is the session id Claude Code records for its process
// (it changes on /clear), or "".
func (h ClaudeHome) currentSession(pid int) string {
	data, err := os.ReadFile(filepath.Join(h.Dir, "sessions", fmt.Sprintf("%d.json", pid)))
	if err != nil {
		return ""
	}
	var rec struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(data, &rec) != nil || !uuidRE.MatchString(rec.SessionID) {
		return ""
	}
	return rec.SessionID
}

// customName is the name the user gave a session with /rename, or "". An
// unreadable transcript is an error: it may be named.
func (h ClaudeHome) customName(sid string) (string, error) {
	claude := &Agent{titleMarkers: claudeTitleMarkers, title: claudeTitleOf} // only reads names
	files, _ := h.transcriptsOf(sid)
	for _, f := range files {
		kind, text, ok, err := claude.sessionName(f)
		if err != nil {
			return "", err
		}
		if ok && kind == "custom" {
			return text, nil
		}
	}
	return "", nil
}

// erase removes every trace Claude Code keeps per session id. No trash, no
// undo. It returns what it could not remove.
func (h ClaudeHome) erase(ids []string) []error {
	if len(ids) == 0 {
		return nil
	}
	var errs []error
	fail := func(sid string, err error) {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("session %s: %w", sid, err))
		}
	}
	dirs, err := h.projectDirs()
	if err != nil {
		fail(strings.Join(ids, ", "), err) // transcripts may not even be found
	}
	touched := map[string]bool{}
	for _, sid := range ids {
		if !uuidRE.MatchString(sid) {
			continue // never let a malformed id turn into a broad match
		}
		files, other := h.transcriptsOf(sid)
		for _, f := range files {
			touched[filepath.Dir(f)] = true
			fail(sid, os.Remove(f))
		}
		for _, o := range other {
			fail(sid, fmt.Errorf("%s is not a regular file, so it was left alone", o))
		}
		doomed := []string{
			filepath.Join(h.Dir, "file-history", sid),
			filepath.Join(h.Dir, "session-env", sid),
		}
		for _, d := range dirs {
			doomed = append(doomed, filepath.Join(d, sid)) // per-session folder next to the transcript
		}
		for _, d := range doomed {
			fail(sid, os.RemoveAll(d))
		}
		todos, err := os.ReadDir(filepath.Join(h.Dir, "todos"))
		fail(sid, err)
		for _, f := range todos {
			if strings.HasPrefix(f.Name(), sid) {
				fail(sid, os.Remove(filepath.Join(h.Dir, "todos", f.Name())))
			}
		}
	}
	// A project folder left empty was only created for us. os.Remove refuses a
	// folder that still holds anything (another session, an empty memory/), so
	// nothing else is ever deleted with it; nor is a symlinked project folder.
	for proj := range touched {
		if st, err := os.Lstat(proj); err == nil && st.IsDir() {
			os.Remove(proj)
		}
	}
	if err := dropHistory(h.Dir, filepath.Join(h.Dir, "history.jsonl"), ids); err != nil {
		errs = append(errs, fmt.Errorf("prompt history: %w", err))
	}
	return errs
}

// dropHistory removes the ids' lines from the prompt history (up-arrow
// recall), which every claude appends to. Claude takes no lock on it, so lines
// appended while it is rewritten are carried over to the new file; asession
// runs ending together take turns through a lock on lockDir.
func dropHistory(lockDir, hist string, ids []string) error {
	unlock, err := lockExclusive(lockDir)
	if err != nil {
		return err
	}
	defer unlock()

	st, err := os.Lstat(hist)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return nil // a symlink, which Claude itself refuses to write to: none of our lines are in it
	}
	f, err := os.Open(hist)
	if err != nil {
		return err
	}
	defer f.Close() // stays the old file after the rename, to catch late appends
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	// a line still being appended is carried over with the late ones
	whole := data[:bytes.LastIndexByte(data, '\n')+1]
	keep, dropped := withoutSessions(whole, ids)
	if !dropped {
		return nil
	}
	if err := replaceFile(hist, keep, st.Mode().Perm()); err != nil {
		return err
	}
	// Whatever reached the old file after our read: the partial line, and any
	// append that opened it before the rename (later ones open the new file).
	// Only whole lines are carried over; a line still being written gets a
	// moment to finish, since half a line would merge with the next append.
	var late []byte
	for wait := 0; ; wait++ {
		late, err = io.ReadAll(io.NewSectionReader(f, int64(len(whole)), 1<<62))
		if err != nil {
			return fmt.Errorf("%s: lines appended during the rewrite may be lost: %w", hist, err)
		}
		if len(late) == 0 || late[len(late)-1] == '\n' || wait == 20 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	complete := late[:bytes.LastIndexByte(late, '\n')+1]
	var lost error
	if len(complete) < len(late) {
		lost = fmt.Errorf("%s: a line another claude was writing during the rewrite was lost", hist)
	}
	if len(complete) == 0 {
		return lost
	}
	complete, _ = withoutSessions(complete, ids)
	out, err := os.OpenFile(hist, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("%s: lines appended during the rewrite were lost: %w", hist, err)
	}
	_, werr := out.Write(complete)
	if cerr := out.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("%s: lines appended during the rewrite were lost: %w", hist, werr)
	}
	return lost
}

// replaceFile atomically replaces path with data: a fresh temp file next to
// it (never following a leftover or planted name), the given mode, flushed to
// disk, then renamed over it.
func replaceFile(path string, data []byte, perm os.FileMode) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".asession-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Chmod(perm); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// lockExclusive takes an advisory lock on dir (held by the open directory
// itself, so no lock file is left behind) and returns the unlock.
func lockExclusive(dir string) (func(), error) {
	d, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		d.Close()
		return nil, err
	}
	return func() {
		syscall.Flock(int(d.Fd()), syscall.LOCK_UN)
		d.Close()
	}, nil
}

// withoutSessions drops the history lines whose sessionId is one of ids. A
// line that merely mentions an id (say, in a pasted prompt) is kept.
func withoutSessions(data []byte, ids []string) ([]byte, bool) {
	doomed := map[string]bool{}
	for _, id := range ids {
		doomed[id] = true
	}
	var keep bytes.Buffer
	dropped := false
	for _, line := range bytes.SplitAfter(data, []byte("\n")) {
		var rec struct {
			SessionID string `json:"sessionId"`
		}
		if mentionsAny(line, ids) && json.Unmarshal(line, &rec) == nil && doomed[rec.SessionID] {
			dropped = true
			continue
		}
		keep.Write(line)
	}
	return keep.Bytes(), dropped
}

func mentionsAny(line []byte, ids []string) bool {
	for _, id := range ids {
		if bytes.Contains(line, []byte(id)) {
			return true
		}
	}
	return false
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
