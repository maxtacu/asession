package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

// errStop ends eachLine early without reporting an error.
var errStop = errors.New("stop")

// eachLine calls fn for every line of the file. Lines can be megabytes long
// (pasted images), so it does not use bufio.Scanner and its token limit.
func eachLine(path string, fn func(line []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if ferr := fn(line); ferr == errStop {
				return nil
			} else if ferr != nil {
				return ferr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// parseIfContains decodes the line as a JSON object if it contains one of the markers.
func parseIfContains(line []byte, markers []string) map[string]any {
	for _, m := range markers {
		if bytes.Contains(line, []byte(m)) {
			var obj map[string]any
			if json.Unmarshal(line, &obj) != nil {
				return nil
			}
			return obj
		}
	}
	return nil
}

func flatten(content any) string {
	switch c := content.(type) {
	case string:
		return strings.TrimSpace(c)
	case []any:
		var parts []string
		for _, p := range c {
			if m, ok := p.(map[string]any); ok {
				parts = append(parts, asString(m["text"]))
			}
		}
		return strings.TrimSpace(strings.Join(parts, " "))
	}
	return ""
}

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// UserPrompts calls fn with each prompt the user typed, in order, until fn
// returns false. Injected context blocks (text starting with "<") are skipped.
func (a *Agent) UserPrompts(path string, fn func(prompt string) bool) error {
	return eachLine(path, func(line []byte) error {
		obj := parseIfContains(line, a.promptMarkers)
		if obj == nil {
			return nil
		}
		if text, ok := a.userPrompt(obj); ok && !fn(text) {
			return errStop
		}
		return nil
	})
}

// userPrompt is the prompt the user typed in this record, collapsed to one line.
func (a *Agent) userPrompt(obj map[string]any) (string, bool) {
	text := flatten(a.prompt(obj))
	if text == "" || strings.HasPrefix(text, "<") {
		return "", false
	}
	return collapse(text), true
}

// Turn is one prompt and what the model wrote back before the next one.
// Tool calls and their results are left out; Thinking is "" when the agent
// kept none in readable form.
type Turn struct {
	Prompt, Thinking, Reply string
}

// Turns reads the whole conversation as prompts with their replies. Anything
// the model wrote before the first prompt is dropped.
func (a *Agent) Turns(path string) ([]Turn, error) {
	var turns []Turn
	markers := append(append([]string{}, a.promptMarkers...), a.replyMarkers...)
	err := eachLine(path, func(line []byte) error {
		obj := parseIfContains(line, markers)
		if obj == nil {
			return nil
		}
		if p, ok := a.userPrompt(obj); ok {
			turns = append(turns, Turn{Prompt: p})
			return nil
		}
		if len(turns) == 0 {
			return nil
		}
		thinking, reply := a.reply(obj)
		t := &turns[len(turns)-1]
		t.Thinking = joinPara(t.Thinking, thinking)
		t.Reply = joinPara(t.Reply, reply)
		return nil
	})
	return turns, err
}

// joinPara appends s to text as a new paragraph; blank s changes nothing.
func joinPara(text, s string) string {
	if s = strings.TrimSpace(s); s == "" {
		return text
	}
	if text == "" {
		return s
	}
	return text + "\n\n" + s
}

// contentBlocks reads Claude and pi message content: its thinking and text
// blocks, each kind joined into paragraphs.
func contentBlocks(content any) (thinking, text string) {
	if s, ok := content.(string); ok {
		return "", s
	}
	blocks, _ := content.([]any)
	for _, b := range blocks {
		m := asMap(b)
		switch m["type"] {
		case "thinking":
			thinking = joinPara(thinking, asString(m["thinking"]))
		case "text":
			text = joinPara(text, asString(m["text"]))
		}
	}
	return thinking, text
}

// SessionName is the session's current name. Kind is "custom" (set by the user) or
// "ai" (Claude Code's automatic title); ok is false if it was never named.
//
// Names can be set at any point, so the whole transcript is read, but only
// lines containing a title marker are parsed. The last record wins, and a
// custom name always beats an auto-generated one.
func (a *Agent) SessionName(path string) (kind, text string, ok bool) {
	kind, text, ok, _ = a.sessionName(path)
	return kind, text, ok
}

// sessionName is SessionName, plus the error if the transcript can't be read
// (it then reports "never named", which is only a guess).
func (a *Agent) sessionName(path string) (kind, text string, ok bool, err error) {
	if a.indexedNames != nil {
		id := a.SessionID(path)
		names, err := a.indexedNames(a, id)
		if name := names[id]; name != "" {
			return "custom", name, true, nil
		}
		return "", "", false, err
	}
	names := map[string]string{}
	err = eachLine(path, func(line []byte) error {
		if obj := parseIfContains(line, a.titleMarkers); obj != nil {
			if k, t, found := a.title(obj); found {
				names[k] = collapse(t)
			}
		}
		return nil
	})
	if err != nil {
		return "", "", false, err
	}
	for _, k := range []string{"custom", "ai"} {
		if names[k] != "" {
			return k, names[k], true, nil
		}
	}
	return "", "", false, nil
}

// CustomName is the name the user gave the session, or "".
func (a *Agent) CustomName(path string) string {
	if kind, text, ok := a.SessionName(path); ok && kind == "custom" {
		return text
	}
	return ""
}

// FirstPrompt is the opening prompt, or "" if there is none or the file is unreadable.
func (a *Agent) FirstPrompt(path string) string {
	first := ""
	_ = a.UserPrompts(path, func(p string) bool { first = p; return false })
	return first
}

// Describe is what the session is about: ★ custom name, else AI title, else first prompt.
func (a *Agent) Describe(path string) string {
	kind, text, _ := a.SessionName(path)
	return a.description(path, kind, text)
}

func (a *Agent) description(path, kind, text string) string {
	if text != "" {
		if kind == "custom" {
			return "★ " + text
		}
		return text
	}
	if p := a.FirstPrompt(path); p != "" {
		return p
	}
	return "(no plain prompt)"
}

// Working reports whether the agent is mid-turn, going by the last turn
// record in the transcript's final megabyte.
func (a *Agent) Working(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	const tail = 1 << 20
	if st, err := f.Stat(); err == nil && st.Size() > tail {
		f.Seek(st.Size()-tail, io.SeekStart) // the first line read may be cut; it won't parse
	}
	working := false
	r := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := r.ReadBytes('\n')
		var obj map[string]any
		if json.Unmarshal(line, &obj) == nil {
			if w, ok := a.turn(obj); ok {
				working = w
			}
		}
		if err != nil {
			return working
		}
	}
}

// ShortID is the first 8 characters of the session id.
func (a *Agent) ShortID(path string) string {
	id := a.SessionID(path)
	if len(id) > 8 {
		id = id[:8]
	}
	return id
}

// Cwd is the directory the session ran in (Claude: any record's cwd; pi: the
// header; Codex: the session_meta payload).
func Cwd(path string) string {
	cwd := ""
	_ = eachLine(path, func(line []byte) error {
		if obj := parseIfContains(line, []string{`"cwd"`}); obj != nil {
			if cwd = asString(obj["cwd"]); cwd == "" {
				cwd = asString(asMap(obj["payload"])["cwd"]) // codex: session_meta
			}
			if cwd != "" {
				return errStop
			}
		}
		return nil
	})
	return cwd
}

// appendRecords appends records to a transcript as JSON lines in one write.
func appendRecords(path string, records []any) error {
	var buf bytes.Buffer
	if missingNewline(path) {
		buf.WriteByte('\n')
	}
	enc := json.NewEncoder(&buf) // Encode adds the trailing newline
	enc.SetEscapeHTML(false)
	for _, rec := range records {
		if err := enc.Encode(rec); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func missingNewline(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return false
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, st.Size()-1); err != nil {
		return false
	}
	return last[0] != '\n'
}
