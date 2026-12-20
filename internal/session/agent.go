// Package session finds, describes, renames, trashes and restores the JSONL
// transcripts that Claude Code, pi and Codex keep for every conversation.
package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// Agent describes where one coding agent keeps its transcripts, how to read
// them, and how to rename, resume, trash and restore its sessions.
type Agent struct {
	Name  string
	Dir   string // its config folder; Root and Trash are inside it
	Root  string // where its sessions live (layout: see layout)
	Trash string // where trashed (or archived) sessions go
	Slug  func(cwd string) string

	// bin is the executable asession runs itself, for an agent managed
	// through its own CLI (codex); the resume and ephemeral commands use PATH.
	bin string

	promptMarkers []string // a line must contain one of these to be a user prompt
	prompt        func(obj map[string]any) any
	replyMarkers  []string // ... or one of these to be the model's reply or thinking
	reply         func(obj map[string]any) (thinking, text string)
	titleMarkers  []string // ... or one of these to be a name record
	title         func(obj map[string]any) (kind, text string, ok bool)
	// turn reports whether a transcript record starts (working) or ends a
	// turn; ok is false for records that say neither.
	turn func(obj map[string]any) (working, ok bool)
	// indexedNames reads external custom names, restricted to one ID when supplied.
	indexedNames func(a *Agent, onlyID string) (map[string]string, error)

	sessionID func(path string) string                           // full session id, parsed from the file name
	setName   func(a *Agent, path, name string) error            // what SetName does
	resume    func(id, path string) []string                     // argv that reopens a session (path may be "")
	newCmd    func(a *Agent, cwd, name string) ([]string, error) // argv that starts a session in cwd, named if name isn't ""
	ephemeral func(a *Agent) (cleanup, error)                    // its part of an ephemeral run
	layout    layout
}

// SessionID is the full session id, parsed from the transcript's file name.
func (a *Agent) SessionID(path string) string { return a.sessionID(path) }

// ResumeCommand is the argv that reopens the session in its agent.
func (a *Agent) ResumeCommand(path string) []string { return a.resume(a.SessionID(path), path) }

// ResumeByID is the argv that reopens a session known only by its id.
func (a *Agent) ResumeByID(id string) []string { return a.resume(id, "") }

// NewCommand is the argv that starts a new session in cwd, named if name isn't "".
func (a *Agent) NewCommand(cwd, name string) ([]string, error) { return a.newCmd(a, cwd, name) }

// nameFlag starts a session with the agent's own naming flag.
func nameFlag(a *Agent, _, name string) ([]string, error) {
	if name == "" {
		return []string{a.Name}, nil
	}
	return []string{a.Name, "--name", name}, nil
}

// SetName names the session the way the agent itself does, so the agent
// shows the new name too.
func (a *Agent) SetName(path, name string) error { return a.setName(a, path, name) }

// RunEphemeral runs a session of this agent that leaves nothing behind.
// start runs an argv that shares the terminal (the caller owns signals).
func (a *Agent) RunEphemeral(args []string, start Starter) (Outcome, error) {
	c, err := a.ephemeral(a)
	if err != nil {
		return Outcome{}, err
	}
	return c.run(args, start, nil)
}

// NotInstalled is the error for an agent binary that isn't on PATH.
func NotInstalled(bin string) error {
	return fmt.Errorf("%s is not installed (not found on PATH)", bin)
}

// Dirs is where the agents keep their data. These must be the folders the
// agent programs themselves use: asession reads the same environment they do
// (and never passes these on to them), so it and they agree.
type Dirs struct {
	Claude string // $CLAUDE_CONFIG_DIR or ~/.claude
	Pi     string // ~/.pi/agent
	Codex  string // $CODEX_HOME or ~/.codex
}

// DefaultDirs reads the agents' folders from the environment and the home
// folder. A relative value is taken against the working directory, so call
// it before changing directory.
func DefaultDirs() Dirs {
	return Dirs{
		Claude: configDir("CLAUDE_CONFIG_DIR", ".claude"),
		Pi:     filepath.Join(home(), ".pi", "agent"),
		Codex:  configDir("CODEX_HOME", ".codex"),
	}
}

// Agents is the supported agents, in display order.
type Agents []*Agent

// NewAgents builds every supported agent on the given folders.
func NewAgents(d Dirs) Agents {
	return Agents{newClaude(d.Claude), newPi(d.Pi), newCodex(d.Codex, "codex")}
}

// Lookup returns the agent with the given name, or nil.
func (as Agents) Lookup(name string) *Agent {
	for _, a := range as {
		if a.Name == name {
			return a
		}
	}
	return nil
}

func newClaude(dir string) *Agent {
	return &Agent{
		Name:          "claude",
		Dir:           dir,
		Root:          filepath.Join(dir, "projects"),
		Trash:         filepath.Join(dir, "deleted-sessions"),
		Slug:          ClaudeSlug,
		promptMarkers: []string{`"type":"user"`, `"type": "user"`},
		prompt: func(obj map[string]any) any {
			if obj["type"] == "user" {
				return asMap(obj["message"])["content"]
			}
			return nil
		},
		replyMarkers: []string{`"type":"assistant"`, `"type": "assistant"`},
		reply: func(obj map[string]any) (string, string) {
			if obj["type"] != "assistant" || obj["isSidechain"] == true { // subagents talk among themselves
				return "", ""
			}
			return contentBlocks(asMap(obj["message"])["content"])
		},
		titleMarkers: claudeTitleMarkers,
		title:        claudeTitleOf,
		turn:         claudeTurn,
		sessionID:    stem, // <uuid>.jsonl
		setName:      appendNameRecords(claudeNameRecords),
		newCmd:       nameFlag,
		resume: func(id, _ string) []string {
			return []string{"claude", "--resume", id}
		},
		ephemeral: func(a *Agent) (cleanup, error) { return claudeHome{a}.ephemeral(), nil },
		layout:    folderLayout,
	}
}

func newPi(dir string) *Agent {
	return &Agent{
		Name:          "pi",
		Dir:           dir,
		Root:          filepath.Join(dir, "sessions"),
		Trash:         filepath.Join(dir, "deleted-sessions"),
		Slug:          PiSlug,
		promptMarkers: []string{`"role":"user"`, `"role": "user"`},
		prompt: func(obj map[string]any) any {
			msg := asMap(obj["message"])
			if obj["type"] == "message" && msg["role"] == "user" {
				return msg["content"]
			}
			return nil
		},
		replyMarkers: []string{`"role":"assistant"`, `"role": "assistant"`},
		reply: func(obj map[string]any) (string, string) {
			msg := asMap(obj["message"])
			if obj["type"] != "message" || msg["role"] != "assistant" {
				return "", ""
			}
			return contentBlocks(msg["content"])
		},
		titleMarkers: []string{`"session_info"`},
		// /name appends a session_info entry; the latest wins and an empty name clears it
		title: func(obj map[string]any) (string, string, bool) {
			if obj["type"] == "session_info" {
				return "custom", asString(obj["name"]), true
			}
			return "", "", false
		},
		turn: func(obj map[string]any) (bool, bool) {
			msg := asMap(obj["message"])
			if obj["type"] != "message" {
				return false, false
			}
			// a tool result or prompt waits on the model; so does a tool call
			return msg["role"] != "assistant" || msg["stopReason"] == "toolUse", true
		},
		sessionID: piSessionID,
		setName:   appendNameRecords(piNameRecords),
		newCmd:    nameFlag,
		resume: func(id, path string) []string {
			if path == "" {
				path = id // pi also takes an id
			}
			return []string{"pi", "--session", path}
		},
		// pi supports this natively: nothing is ever written
		ephemeral: func(*Agent) (cleanup, error) {
			return cleanup{agent: "pi", noSave: true, start: func(args []string) (string, []string, error) {
				return "", append([]string{"pi", "--no-session"}, args...), nil
			}}, nil
		},
		layout: folderLayout,
	}
}

func newCodex(dir, bin string) *Agent {
	return &Agent{
		Name:  "codex",
		Dir:   dir,
		Root:  filepath.Join(dir, "sessions"),
		Trash: filepath.Join(dir, "archived_sessions"),
		Slug:  ClaudeSlug, // Codex has no project folders; this labels the session's cwd
		bin:   bin,
		// prompts as the TUI shows them; the model-facing user messages also carry injected AGENTS.md text
		promptMarkers: []string{`"UserMessage"`},
		prompt: func(obj map[string]any) any {
			p := asMap(obj["payload"])
			item := asMap(p["item"])
			if obj["type"] == "event_msg" && p["type"] == "item_completed" && item["type"] == "UserMessage" {
				return item["content"]
			}
			return nil
		},
		replyMarkers: []string{`"AgentMessage"`, `"Reasoning"`},
		reply:        codexReply,
		turn: func(obj map[string]any) (bool, bool) {
			if obj["type"] != "event_msg" {
				return false, false
			}
			switch asMap(obj["payload"])["type"] {
			case "task_started":
				return true, true
			case "task_complete", "turn_aborted":
				return false, true
			}
			return false, false
		},
		indexedNames: codexNames,
		sessionID:    codexSessionID,
		setName:      codexSetName,
		resume: func(id, _ string) []string {
			return []string{"codex", "resume", id}
		},
		newCmd:    codexNew,
		ephemeral: codexEphemeral,
		layout:    codexLayout,
	}
}

func stem(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
}

// piSessionID: <timestamp>_<uuid>.jsonl -> <uuid>.
func piSessionID(path string) string {
	id := stem(path)
	if i := strings.LastIndex(id, "_"); i >= 0 {
		id = id[i+1:]
	}
	return id
}

// appendNameRecords is SetName for agents that name a session by appending
// records to its transcript: compact JSON, no HTML escaping, one write, and a
// newline first if the file lacks a trailing one.
func appendNameRecords(build func(path, name string) ([]any, error)) func(*Agent, string, string) error {
	return func(_ *Agent, path, name string) error {
		records, err := build(path, name)
		if err != nil {
			return err
		}
		return appendRecords(path, records)
	}
}

var claudeTitleMarkers = []string{`"custom-title"`, `"ai-title"`}

func claudeTitleOf(obj map[string]any) (string, string, bool) {
	switch obj["type"] {
	case "custom-title":
		return "custom", asString(obj["customTitle"]), true
	case "ai-title":
		return "ai", asString(obj["aiTitle"]), true
	}
	return "", "", false
}

type claudeTitle struct {
	Type        string `json:"type"`
	CustomTitle string `json:"customTitle"`
	SessionID   string `json:"sessionId"`
}

type claudeAgentName struct {
	Type      string `json:"type"`
	AgentName string `json:"agentName"`
	SessionID string `json:"sessionId"`
}

func claudeNameRecords(path, name string) ([]any, error) {
	sid := stem(path)
	return []any{
		claudeTitle{"custom-title", name, sid},
		claudeAgentName{"agent-name", name, sid},
	}, nil
}

type piSessionInfo struct {
	Type      string  `json:"type"`
	ID        string  `json:"id"`
	ParentID  *string `json:"parentId"`
	Timestamp string  `json:"timestamp"`
	Name      string  `json:"name"`
}

func piNameRecords(path, name string) ([]any, error) {
	// pi entries form a tree: hang the new one off the last entry
	var parent *string
	err := eachLine(path, func(line []byte) error {
		var obj map[string]any
		if json.Unmarshal(line, &obj) == nil {
			if id := asString(obj["id"]); id != "" {
				parent = &id
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	id := make([]byte, 4)
	_, _ = rand.Read(id)
	return []any{piSessionInfo{
		Type:      "session_info",
		ID:        hex.EncodeToString(id),
		ParentID:  parent,
		Timestamp: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		Name:      name,
	}}, nil
}

// ClaudeSlug: /home/jane.doe/x -> -home-jane-doe-x (every non-alphanumeric -> dash).
func ClaudeSlug(cwd string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return '-'
	}, cwd)
}

// PiSlug: /home/jane.doe/x -> --home-jane.doe-x-- (only separators -> dash).
func PiSlug(cwd string) string {
	inner := strings.TrimLeft(cwd, `/\`)
	inner = strings.NewReplacer("/", "-", `\`, "-", ":", "-").Replace(inner)
	return "--" + inner + "--"
}

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

// configDir is $env, with a leading ~ expanded, or ~/fallback.
func configDir(env, fallback string) string {
	dir := os.Getenv(env)
	if dir == "" {
		return filepath.Join(home(), fallback)
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		dir = filepath.Join(home(), dir[1:])
	}
	return dir
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

// claudeTurn: the model is working after a prompt or tool result, and while
// its message is streaming (no stop_reason yet) or calls a tool.
func claudeTurn(obj map[string]any) (bool, bool) {
	if obj["isSidechain"] == true || obj["isMeta"] == true {
		return false, false // subagents and injected context
	}
	msg := asMap(obj["message"])
	switch obj["type"] {
	case "assistant":
		r := msg["stop_reason"]
		return r == nil || r == "tool_use", true
	case "user":
		text := flatten(msg["content"])
		if strings.HasPrefix(text, "<command-name>") || strings.HasPrefix(text, "<local-command") {
			return false, false // a slash command: the model may never answer
		}
		return !strings.HasPrefix(text, "[Request interrupted"), true
	}
	return false, false
}

// codexReply reads the items Codex's TUI shows: its messages, and the
// summaries of its reasoning (the reasoning itself is stored encrypted).
func codexReply(obj map[string]any) (string, string) {
	p := asMap(obj["payload"])
	item := asMap(p["item"])
	if obj["type"] != "event_msg" || p["type"] != "item_completed" {
		return "", ""
	}
	switch item["type"] {
	case "AgentMessage":
		var text string
		blocks, _ := item["content"].([]any)
		for _, b := range blocks {
			text = joinPara(text, asString(asMap(b)["text"]))
		}
		return "", text
	case "Reasoning":
		var thinking string
		for _, key := range []string{"summary_text", "raw_content"} {
			parts, _ := item[key].([]any)
			for _, part := range parts {
				if s, ok := part.(string); ok {
					thinking = joinPara(thinking, s)
				} else {
					thinking = joinPara(thinking, asString(asMap(part)["text"]))
				}
			}
		}
		return thinking, ""
	}
	return "", ""
}
