package session

// Claude Code has no mode that saves nothing, so an ephemeral run starts it
// with a session id chosen here, follows the id Claude records for its process
// (it changes on /clear), and afterwards erases every trace of those sessions.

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
	"sort"
	"strings"
	"syscall"
	"time"
)

// claudeHome is the claude agent's config folder, as an ephemeral run sees it.
type claudeHome struct{ a *Agent }

func (h claudeHome) dir() string      { return h.a.Dir }
func (h claudeHome) projects() string { return h.a.Root }

// claudeResumeFlags would point Claude at an existing (persistent) session, which we'd then erase.
var claudeResumeFlags = map[string]bool{
	"-r": true, "--resume": true, "-c": true, "--continue": true, "--session-id": true, "--fork-session": true,
}

// ephemeral is how an ephemeral run handles the claude agent's sessions.
func (h claudeHome) ephemeral() cleanup {
	return cleanup{
		agent:  "claude",
		reopen: claudeResumeFlags,
		start: func(args []string) (string, []string, error) {
			sid := newUUID()
			return sid, append([]string{"claude", "--session-id", sid}, args...), nil
		},
		sessions: h.sessionIDs,
		current:  h.currentSession,
		renamed:  h.customName,
		nearby:   h.nearby,
		erase:    h.erase,
	}
}

// projectDirs lists the project folders, following symlinked ones. It reads
// the directory rather than globbing, so a config dir containing *, ? or [ works.
// A missing projects/ is not an error.
func (h claudeHome) projectDirs() ([]string, error) {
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
func (h claudeHome) transcriptsOf(sid string) (files, other []string) {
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
func (h claudeHome) sessionIDs() (map[string]bool, error) {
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

// nearby lists the sessions in the project folders that hold transcripts of
// ours: the ones an ephemeral run may have created without being told.
func (h claudeHome) nearby(ours map[string]bool) []string {
	dirs := map[string]bool{}
	for sid := range ours {
		files, _ := h.transcriptsOf(sid)
		for _, f := range files {
			dirs[filepath.Dir(f)] = true
		}
	}
	var out []string
	for d := range dirs {
		entries, _ := os.ReadDir(d)
		for _, e := range entries {
			if name := e.Name(); !e.IsDir() && strings.HasSuffix(name, ".jsonl") {
				out = append(out, strings.TrimSuffix(name, ".jsonl"))
			}
		}
	}
	sort.Strings(out)
	return out
}

// currentSession is the session id Claude Code records for its process
// (it changes on /clear), or "".
func (h claudeHome) currentSession(pid int) string {
	data, err := os.ReadFile(filepath.Join(h.dir(), "sessions", fmt.Sprintf("%d.json", pid)))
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
func (h claudeHome) customName(sid string) (string, error) {
	files, _ := h.transcriptsOf(sid)
	for _, f := range files {
		kind, text, ok, err := h.a.sessionName(f)
		if err != nil {
			return "", err
		}
		if ok && kind == "custom" {
			return text, nil
		}
	}
	return "", nil
}

// claudeLayout is folderLayout, but a delete erases every trace of the session.
var claudeLayout = layout{
	list: folderLayout.list,
	remove: func(a *Agent, path string) error {
		_, errs := claudeHome{a}.erase([]string{a.SessionID(path)})
		return errors.Join(errs...)
	},
}

// erase removes every trace Claude Code keeps per session id. No
// undo. It returns the ids it could not fully remove, and why.
func (h claudeHome) erase(ids []string) (map[string]bool, []error) {
	if len(ids) == 0 {
		return nil, nil
	}
	failed := map[string]bool{}
	var errs []error
	fail := func(sid string, err error) {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed[sid] = true
			errs = append(errs, fmt.Errorf("session %s: %w", sid, err))
		}
	}
	dirs, err := h.projectDirs()
	if err != nil { // transcripts may not even be found
		for _, sid := range ids {
			failed[sid] = true
		}
		errs = append(errs, fmt.Errorf("session %s: %w", strings.Join(ids, ", "), err))
	}
	touched := map[string]bool{}
	for _, sid := range ids {
		if !uuidRE.MatchString(sid) {
			// never let a malformed id turn into a broad match
			failed[sid] = true
			errs = append(errs, fmt.Errorf("session %q: not a session id, so nothing was erased for it", sid))
			continue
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
			filepath.Join(h.dir(), "file-history", sid),
			filepath.Join(h.dir(), "session-env", sid),
		}
		for _, d := range dirs {
			doomed = append(doomed, filepath.Join(d, sid)) // per-session folder next to the transcript
		}
		for _, d := range doomed {
			fail(sid, os.RemoveAll(d))
		}
		todos, err := os.ReadDir(filepath.Join(h.dir(), "todos"))
		fail(sid, err)
		for _, f := range todos {
			if strings.HasPrefix(f.Name(), sid) {
				fail(sid, os.Remove(filepath.Join(h.dir(), "todos", f.Name())))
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
	if err := dropHistory(h.dir(), filepath.Join(h.dir(), "history.jsonl"), ids); err != nil {
		for _, sid := range ids { // their lines may still be there
			failed[sid] = true
		}
		errs = append(errs, fmt.Errorf("prompt history: %w", err))
	}
	return failed, errs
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
