package session

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// Session is one transcript on disk.
type Session struct {
	Agent   *Agent
	Path    string
	Project string // the project folder's name (a slug of the working directory)
	ModTime time.Time
	Size    int64
	About   string // see Agent.Describe
	Working bool   // the agent is mid-turn (checked only within LiveWindow)
	Group   string // asession group path ("a/b"), "" for none (see Groups)
}

// dirs lists the non-hidden subdirectories of dir, sorted by name (missing dir -> none).
func dirs(dir string) []string {
	entries, _ := os.ReadDir(dir) // sorted by name
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// transcripts lists the *.jsonl files directly inside dir.
func transcripts(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".jsonl") && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// layout is how an agent stores, trashes and restores its sessions.
type layout struct {
	list      func(a *Agent) []Session // About is left for List to fill in
	remove    func(a *Agent, path string, purge bool, stamp string) error
	listTrash func(a *Agent) []Trashed
	restore   func(a *Agent, path string) (dest string, err error)
}

// folderLayout is <root>/<project>/<session>.jsonl, trashed by moving the file
// to <trash>/<stamp>/<project>/ (claude, pi).
var folderLayout = layout{
	list: func(a *Agent) []Session {
		var out []Session
		for _, proj := range dirs(a.Root) {
			for _, f := range transcripts(proj) {
				if s, ok := stat(a, f, filepath.Base(proj)); ok {
					out = append(out, s)
				}
			}
		}
		return out
	},
	remove: func(a *Agent, path string, purge bool, stamp string) error {
		if purge {
			return os.Remove(path)
		}
		return move(path, filepath.Join(a.Trash, stamp, filepath.Base(filepath.Dir(path)), filepath.Base(path)))
	},
	listTrash: func(a *Agent) []Trashed {
		var out []Trashed
		for _, batch := range dirs(a.Trash) {
			_ = filepath.WalkDir(batch, func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
					out = append(out, Trashed{Target{a, p}, filepath.Base(batch), filepath.Base(filepath.Dir(p))})
				}
				return nil
			})
		}
		return out
	},
	restore: func(a *Agent, path string) (string, error) {
		dest := filepath.Join(a.Root, filepath.Base(filepath.Dir(path)), filepath.Base(path))
		return dest, move(path, dest)
	},
}

func stat(a *Agent, path, project string) (Session, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return Session{}, false
	}
	return Session{Agent: a, Path: path, Project: project, ModTime: st.ModTime(), Size: st.Size()}, true
}

// describeCache remembers transcript descriptions between List calls, so a
// repeated List (the picker polls) only rereads files that changed. A Claude or
// pi rename appends to the transcript, so it changes the file's mtime and size.
var describeCache = struct {
	sync.Mutex
	m map[string]cachedAbout
}{m: map[string]cachedAbout{}}

type cachedAbout struct {
	mod   time.Time
	size  int64
	about string
}

// describe is Agent.Describe through describeCache.
func describe(s *Session) string {
	describeCache.Lock()
	c, ok := describeCache.m[s.Path]
	describeCache.Unlock()
	if ok && c.mod.Equal(s.ModTime) && c.size == s.Size {
		return c.about
	}
	about := s.Agent.Describe(s.Path)
	describeCache.Lock()
	describeCache.m[s.Path] = cachedAbout{s.ModTime, s.Size, about}
	describeCache.Unlock()
	return about
}

// List finds every session of the given agents whose project name contains
// one of the filters (no filters: all), newest first.
func List(agents []*Agent, filters []string) []Session {
	var out []Session
	indexed := make(map[*Agent]map[string]string)
	for _, a := range agents {
		start := len(out)
		for _, s := range a.layout.list(a) {
			if len(filters) == 0 || containsAny(s.Project, filters) {
				out = append(out, s)
			}
		}
		if len(out) > start && a.indexedNames != nil {
			// A failed index read falls back to prompts, as Describe does.
			indexed[a], _ = a.indexedNames(a, "")
		}
	}
	// Read transcript descriptions in parallel.
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.NumCPU())
	for i := range out {
		wg.Add(1)
		sem <- struct{}{}
		go func(s *Session) {
			defer func() { <-sem; wg.Done() }()
			// shortcut: an agent killed mid-turn shows as working until LiveWindow passes
			s.Working = time.Since(s.ModTime) < LiveWindow && s.Agent.Working(s.Path)
			if names, ok := indexed[s.Agent]; ok {
				s.About = s.Agent.description(s.Path, "custom", names[s.Agent.SessionID(s.Path)])
			} else {
				// Only here: an indexed agent's rename changes the index, not the transcript.
				s.About = describe(s)
			}
		}(&out[i])
	}
	wg.Wait()
	// Forget transcripts this List didn't see (deleted, moved, or filtered out).
	seen := make(map[string]bool, len(out))
	for _, s := range out {
		seen[s.Path] = true
	}
	describeCache.Lock()
	for path := range describeCache.m {
		if !seen[path] {
			delete(describeCache.m, path)
		}
	}
	describeCache.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].ModTime.After(out[j].ModTime) })
	return out
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// segments turns a project folder name into path segments, normalised so both agents' slugs agree.
func segments(name string) []string {
	return strings.Split(strings.Trim(ClaudeSlug(strings.Trim(name, "-")), "-"), "-")
}

// CommonDepth is how many leading segments every project folder shares (the home path).
func CommonDepth(names []string) int {
	var segs [][]string
	for _, n := range names {
		if n != "" {
			segs = append(segs, segments(n))
		}
	}
	if len(segs) < 2 {
		return 0
	}
	for depth := 0; ; depth++ {
		for _, s := range segs {
			if depth >= len(s) || s[depth] != segs[0][depth] {
				return depth
			}
		}
	}
}

// ShortProject drops the first strip segments: home-jane-src-webapp -> webapp.
func ShortProject(name string, strip int) string {
	parts := segments(name)
	if strip < len(parts) {
		if s := strings.Join(parts[strip:], "-"); s != "" {
			return s
		}
	}
	return parts[len(parts)-1]
}

// Projects returns the distinct project names of the sessions, for CommonDepth.
func Projects(ss []Session) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range ss {
		if !seen[s.Project] {
			seen[s.Project] = true
			out = append(out, s.Project)
		}
	}
	sort.Strings(out)
	return out
}

// LiveWindow: a session touched this recently is almost certainly in use right now.
const LiveWindow = 2 * time.Minute

const rowFormat = "%s%-12s  %9s  %-6s  %s  %-8s  %s"

var RowHeader = fmt.Sprintf(rowFormat, " ", "Modified", "Size", "Agent", fit("Project", 22), "ID", "About")

// Row is the session's line in the picker.
func Row(s Session, now time.Time, strip int) string {
	live := " "
	if now.Sub(s.ModTime) < LiveWindow {
		live = "*"
	}
	return fmt.Sprintf(rowFormat,
		live,
		s.ModTime.Format("Jan 02 15:04"),
		fmt.Sprintf("%.1fMB", float64(s.Size)/1048576),
		s.Agent.Name,
		fit(ShortProject(s.Project, strip), 22),
		s.Agent.ShortID(s.Path),
		s.About,
	)
}

// fit truncates and pads a column to n terminal cells.
func fit(s string, n int) string {
	s = ansi.Truncate(s, n, "")
	return s + strings.Repeat(" ", n-ansi.StringWidth(s))
}

// Target is a transcript to delete or restore.
type Target struct {
	Agent *Agent
	Path  string
}

// Remove moves the sessions to their agent's trash (or deletes them if
// purge) and returns a one-line report.
func Remove(targets []Target, purge bool) (string, error) {
	report := func(n int) string {
		if purge {
			return fmt.Sprintf("Deleted %d session(s) permanently.", n)
		}
		if n < len(targets) {
			return fmt.Sprintf("Moved %d session(s) to trash.", n)
		}
		return fmt.Sprintf("Moved %d session(s) to trash.   Undo with: asession --restore", n)
	}
	stamp := time.Now().Format("20060102-150405")
	for i, t := range targets {
		if err := t.Agent.layout.remove(t.Agent, t.Path, purge, stamp); err != nil {
			return report(i), err
		}
	}
	return report(len(targets)), nil
}

func move(src, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := renameExclusive(src, dest); err != nil {
		return &os.LinkError{Op: "move", Old: src, New: dest, Err: err}
	}
	return nil
}

// Trashed is a session in an agent's trash.
type Trashed struct {
	Target
	Batch   string // when it was trashed: the timestamp folder (claude, pi) or archive time (codex)
	Project string
}

// ListTrash finds trashed sessions, newest batch first.
func ListTrash(agents []*Agent) []Trashed {
	var out []Trashed
	for _, a := range agents {
		out = append(out, a.layout.listTrash(a)...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Batch > out[j].Batch })
	return out
}

const trashRowFormat = "%-18s %-6s %s %s"

var TrashRowHeader = fmt.Sprintf(trashRowFormat, "Timestamp", "Agent", fit("Project", 24), "ID")

// TrashRow is a trashed session's line in the restore picker.
func TrashRow(t Trashed, strip int) string {
	return fmt.Sprintf(trashRowFormat, t.Batch, t.Agent.Name,
		fit(ShortProject(t.Project, strip), 24), t.Agent.ShortID(t.Path))
}

// Restore puts a trashed session back where its agent finds it and returns
// where it went.
func Restore(t Target) (string, error) {
	return t.Agent.layout.restore(t.Agent, t.Path)
}
