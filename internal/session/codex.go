package session

// Codex keeps its sessions differently from claude and pi:
//
//   - transcripts are <root>/YYYY/MM/DD/rollout-<timestamp>-<uuid>.jsonl, with
//     the working directory in the first record instead of a project folder
//     (older ones are zstd-compressed *.jsonl.zst; those are not listed);
//   - a SQLite database indexes them, so asession never moves or writes them
//     itself: trash, restore, delete and rename go through codex;
//   - names live in <home>/session_index.jsonl (the latest entry per id wins)
//     and in the database, both written by the app server's thread/name/set.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// codexServerTimeout bounds one app-server conversation, in case codex hangs.
const codexServerTimeout = 60 * time.Second

func isCodexTranscript(name string) bool {
	return strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl") && !strings.HasPrefix(name, ".")
}

// codexSessionID: rollout-<timestamp>-<uuid>.jsonl -> <uuid>.
func codexSessionID(path string) string {
	s := stem(path)
	if len(s) > 36 && uuidRE.MatchString(s[len(s)-36:]) {
		return s[len(s)-36:]
	}
	return s
}

func codexSession(a *Agent, path string) (Session, bool) {
	return stat(a, path, a.Slug(Cwd(path)))
}

var codexLayout = layout{
	list: func(a *Agent) []Session {
		var out []Session
		_ = filepath.WalkDir(a.Root, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() && isCodexTranscript(d.Name()) {
				if s, ok := codexSession(a, p); ok {
					out = append(out, s)
				}
			}
			return nil
		})
		return out
	},
	remove: func(a *Agent, path string, purge bool, _ string) error {
		if purge {
			return codexCmd(a, "delete", "--force", a.SessionID(path))
		}
		return codexCmd(a, "archive", a.SessionID(path))
	},
	listTrash: func(a *Agent) []Trashed {
		entries, _ := os.ReadDir(a.Trash)
		var out []Trashed
		for _, e := range entries {
			if !e.Type().IsRegular() || !isCodexTranscript(e.Name()) {
				continue
			}
			p := filepath.Join(a.Trash, e.Name())
			if s, ok := codexSession(a, p); ok {
				out = append(out, Trashed{Target{a, p}, s.ModTime.Format("20060102-150405"), s.Project})
			}
		}
		return out
	},
	restore: func(a *Agent, path string) (string, error) {
		if err := codexCmd(a, "unarchive", a.SessionID(path)); err != nil {
			return "", err
		}
		// codex files it back under the day in its name: rollout-YYYY-MM-DDT...
		name := filepath.Base(path)
		if day := strings.TrimPrefix(name, "rollout-"); len(day) >= 10 {
			if t, err := time.Parse("2006-01-02", day[:10]); err == nil {
				return filepath.Join(a.Root, t.Format("2006"), t.Format("01"), t.Format("02"), name), nil
			}
		}
		return a.Root, nil
	},
}

// codexNames reads the latest name for each thread. An empty name clears it.
func codexNames(a *Agent, onlyID string) (map[string]string, error) {
	names := make(map[string]string)
	index := filepath.Join(a.Dir, "session_index.jsonl")
	err := eachLine(index, func(line []byte) error {
		if onlyID != "" && !bytes.Contains(line, []byte(onlyID)) {
			return nil
		}
		var e struct {
			ID         string `json:"id"`
			ThreadName string `json:"thread_name"`
		}
		if json.Unmarshal(line, &e) == nil && e.ID != "" && (onlyID == "" || e.ID == onlyID) {
			names[e.ID] = collapse(e.ThreadName)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return names, nil
}

// codexSetName renames the session through the app server, which updates the
// database and appends to session_index.jsonl, exactly as /rename does.
func codexSetName(a *Agent, path, name string) error {
	id := a.SessionID(path)
	s, err := startCodexServer(a)
	if err != nil {
		return err
	}
	defer s.close()
	// thread/name/set only finds threads the server has loaded
	if _, err := s.call("thread/resume", map[string]any{"threadId": id}); err != nil {
		return err
	}
	_, err = s.call("thread/name/set", map[string]any{"threadId": id, "name": name})
	return err
}

// codexEphemeral is how an ephemeral run handles Codex sessions: create a
// thread, resume it in the terminal and delete it when codex exits.
//
// Two things an ephemeral run can do for Claude it can't do for Codex:
//   - keep a session the user named: Codex names every interactive thread
//     itself (a generated title) and records nothing that tells a user's name
//     from its own, so a name says nothing about wanting to keep it;
//   - follow /new: Codex records no thread per process, so a thread that
//     appears in the same directory meanwhile is reported as unclaimed.
//
// Codex has a no-save mode (thread/start {ephemeral: true}), but `codex
// resume` needs the thread's rollout file and the TUI has no --ephemeral
// flag. If either changes, this can become a noSave cleanup like pi's.
func codexEphemeral(a *Agent) (cleanup, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return cleanup{}, err
	}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	here := func() map[string]bool {
		ids := map[string]bool{}
		for _, id := range codexIDsIn(a, cwd) {
			ids[id] = true
		}
		return ids
	}
	return cleanup{
		agent:  "codex",
		reopen: codexResumeFlags,
		start: func(args []string) (string, []string, error) {
			id, err := codexStartThread(a, cwd, "")
			if err != nil {
				return "", nil, err
			}
			return id, append([]string{"codex", "resume", id}, args...), nil
		},
		sessions: func() (map[string]bool, error) { return here(), nil },
		nearby: func(map[string]bool) []string {
			ids := codexIDsIn(a, cwd)
			slices.Sort(ids)
			return ids
		},
		erase: func(ids []string) (map[string]bool, []error) {
			failed := map[string]bool{}
			var errs []error
			for _, id := range ids {
				if err := codexCmd(a, "delete", "--force", id); err != nil {
					failed[id] = true
					errs = append(errs, err)
				}
			}
			return failed, errs
		},
	}, nil
}

// codexStartThread creates a thread in cwd, named if name isn't "". A name
// set before the first prompt survives Codex's own titling.
func codexStartThread(a *Agent, cwd, name string) (string, error) {
	s, err := startCodexServer(a)
	if err != nil {
		return "", err
	}
	defer s.close()
	res, err := s.call("thread/start", map[string]any{"cwd": cwd})
	if err != nil {
		return "", err
	}
	var started struct {
		Thread struct{ ID string } `json:"thread"`
	}
	if json.Unmarshal(res, &started) != nil || !uuidRE.MatchString(started.Thread.ID) {
		return "", fmt.Errorf("codex thread/start returned no thread id: %s", res)
	}
	id := started.Thread.ID
	if name != "" {
		if _, err := s.call("thread/name/set", map[string]any{"threadId": id, "name": name}); err != nil {
			return "", err
		}
	}
	return id, nil
}

// codexNew starts a named session: a named thread, resumed in the terminal.
func codexNew(a *Agent, cwd, name string) ([]string, error) {
	if name == "" {
		return []string{"codex"}, nil
	}
	id, err := codexStartThread(a, cwd, name)
	if err != nil {
		return nil, err
	}
	return []string{"codex", "resume", id}, nil
}

// codexResumeFlags would point `codex resume <id>` at another thread, which
// would then be erased. Arguments follow `codex resume <id>`, so subcommands
// like fork can't apply; --all only changes what the picker lists.
var codexResumeFlags = map[string]bool{"--last": true}

func codexIDsIn(a *Agent, cwd string) []string {
	var ids []string
	for _, s := range a.layout.list(a) {
		if Cwd(s.Path) == cwd {
			ids = append(ids, a.SessionID(s.Path))
		}
	}
	return ids
}

// codexCmd runs `codex args...` (the agent's bin), turning a failure into an
// error with codex's message.
func codexCmd(a *Agent, args ...string) error {
	out, err := exec.Command(a.bin, args...).CombinedOutput()
	if err == nil {
		return nil
	}
	if _, lookErr := exec.LookPath(a.bin); lookErr != nil {
		return NotInstalled(a.bin)
	}
	msg := strings.TrimSpace(string(out))
	if i := strings.LastIndex(msg, "\n"); i >= 0 {
		msg = msg[i+1:]
	}
	return fmt.Errorf("codex %s: %s", strings.Join(args, " "), strings.TrimPrefix(msg, "Error: "))
}

// codexServer is one conversation with `codex app-server` (JSON-RPC, one
// message per line on stdin/stdout).
type codexServer struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	out   *bufio.Reader
	next  int
	timer *time.Timer
}

func startCodexServer(a *Agent) (*codexServer, error) {
	cmd := exec.Command(a.bin, "app-server")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		if _, lookErr := exec.LookPath(a.bin); lookErr != nil {
			return nil, NotInstalled(a.bin)
		}
		return nil, fmt.Errorf("cannot start codex app-server: %v", err)
	}
	s := &codexServer{cmd: cmd, in: in, out: bufio.NewReader(stdout)}
	s.timer = time.AfterFunc(codexServerTimeout, func() { _ = cmd.Process.Kill() })
	_, err = s.call("initialize", map[string]any{"clientInfo": map[string]any{"name": "asession", "version": "1"}})
	if err == nil {
		err = s.send(map[string]any{"method": "initialized"})
	}
	if err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *codexServer) send(msg any) error {
	line, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = s.in.Write(append(line, '\n'))
	return err
}

// call sends a request and returns its result, skipping notifications and
// the server's own requests on the way.
func (s *codexServer) call(method string, params any) (json.RawMessage, error) {
	s.next++
	id := s.next
	if err := s.send(map[string]any{"method": method, "id": id, "params": params}); err != nil {
		return nil, fmt.Errorf("codex app-server %s: %v", method, err)
	}
	for {
		line, err := s.out.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("codex app-server %s: no reply (%v)", method, err)
		}
		var msg struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &msg) != nil || msg.Method != "" || msg.ID == nil || *msg.ID != id {
			continue
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("codex %s: %s", method, msg.Error.Message)
		}
		return msg.Result, nil
	}
}

func (s *codexServer) close() {
	_ = s.in.Close()
	_ = s.cmd.Wait()
	s.timer.Stop()
}
