# asession

[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

**One picker for all your coding-agent sessions.** Browse, search, reopen, rename
and clean up your [Claude Code](https://docs.anthropic.com/en/docs/claude-code),
[pi](https://github.com/badlogic/pi-mono) and [Codex](https://github.com/openai/codex)
history from a single terminal UI — and start throwaway sessions that leave no trace.

![asession picker: sessions from Claude Code, pi and Codex in one list, with a preview of the selected session's prompts](docs/demo/picker.png)

```bash
brew install maxtacu/tap/asession
asession
```

## Why

Every conversation you have with a coding agent is saved forever. After a few weeks
`/resume` is a wall of one-off questions, you can't find the session where you
actually fixed that bug, and `~/.claude` quietly grows by hundreds of megabytes.
None of the agents lets you delete a single session.

`asession` fixes that:

- 🔎 **See what every session was about** — its name, Claude's auto-title, or your
  opening prompt, plus a preview of every prompt you typed.
- 🚀 **Jump back in** — `Enter` reopens the session in the right agent, in the right
  project directory.
- 🧹 **Clean up safely** — delete one session or fifty; they go to a trash folder,
  and `asession --restore` brings them back.
- ✏️ **Rename** — writes the same record the agent's own `/rename` does, so the agent
  sees the new name too.
- ➕ **Start new sessions** — `n` opens a popup to start Claude Code, pi or Codex in
  the highlighted session's directory (or any other), optionally named.
- 👻 **Ephemeral sessions** — `asession claude` works exactly like `claude`, but the
  session is erased the moment you quit. Perfect for quick questions that shouldn't
  clutter your history.
- 🧩 **All agents, one list** — Claude Code, pi and Codex side by side, across every
  project, newest first. Fuzzy search narrows it down instantly.
- 📦 **Single static binary** — no runtime dependencies, nothing to configure.

## Install

With [Homebrew](https://brew.sh) (macOS and Linux):

```bash
brew install maxtacu/tap/asession
```

Prebuilt binaries for macOS and Linux are also on the
[Releases](https://github.com/maxtacu/asession/releases) page. With Go:

```bash
go install github.com/maxtacu/asession/cmd/asession@latest
```

That puts `asession` in `$(go env GOPATH)/bin`. Building needs Go 1.24+; running
needs nothing. Or build from a clone:

```bash
git clone https://github.com/maxtacu/asession ~/src/asession
cd ~/src/asession
go build -o bin/asession ./cmd/asession
mkdir -p ~/.local/bin
ln -sf ~/src/asession/bin/asession ~/.local/bin/asession
```

Any directory on your `PATH` works; you can also just copy `bin/asession` there.

## Quick start

```bash
asession                  # every session, across every project, all agents
asession .                # only the current directory's project
asession myapp            # only projects whose folder name matches "myapp"
asession --claude         # only Claude Code sessions (also --pi, --codex)
asession --pi .           # filters combine
asession --restore        # bring trashed sessions back
asession --purge          # make d delete outright instead of trashing

asession claude [ARGS]    # ephemeral Claude Code session
asession pi [ARGS]        # ephemeral pi session
asession codex [ARGS]     # ephemeral Codex session
```

`--claude`, `--pi` and `--codex` (with dashes) filter the picker and work with every
other option, `--restore` included. `claude`, `pi` and `codex` (without dashes) launch
an ephemeral session instead, so they can't be used as project filters.

### Keys

| Key | Action |
|---|---|
| `↑` / `↓` | move the highlight |
| `Enter` | open the highlighted session in its agent (`claude --resume` / `pi --session` / `codex resume`) |
| `Space` / `Tab` | toggle the highlighted session (the highlight stays put) |
| `d` | delete the selected sessions — or the highlighted one if none are selected — after a `y`/`n` prompt |
| `r` | rename the highlighted session; the current name is pre-filled, `Enter` saves, `Esc` cancels |
| `g` | add the selected sessions (or the highlighted one) to a group; type to filter or name a new one, `a/b` nests, `Tab` completes |
| `←` / `→` | fold / unfold a group (`←` on a session jumps to its group); `Enter` or `Space` on a group toggles it |
| `n` | start a new session: pick the agent (`←`/`→`), the directory (pre-filled with the highlighted session's) and an optional name; `Tab` / `↑` / `↓` move between fields, `Enter` starts it, `Esc` cancels |
| `/` | fuzzy search (space-separated terms must all match); `Esc` keeps the filter, a second `Esc` clears it |
| `Shift-↑` / `Shift-↓` | scroll the preview pane |
| `→` on a session | read its replies: `↑`/`↓` move through the prompts, `Space` shows or hides the model's thinking and reply, `←`/`Esc` goes back |
| `Esc` | back out: cancel a prompt, leave search, clear the filter, then quit |

`--restore` uses a plainer picker: type to filter, select with Space, restore with
Enter (the highlighted session if none are selected), `Esc` cancels.

## The picker

Columns: last used, transcript size, agent, project, session id, and what the
session is about — the first of:

1. the name you gave it (`/rename` in Claude Code, `/name` in pi), or Codex's
   thread name (typed or generated; Codex doesn't say which), marked with `★`
2. the title Claude Code generated for it automatically
3. your opening prompt

A leading `*` marks a session touched in the last two minutes — almost certainly the
one you are sitting in, so leave it alone. Search for `pi`, `claude` or `codex` to
narrow to one agent.

The preview pane on the right shows the session's name, if it has one, then replays
every prompt *you* typed. Press `→` to move into it and open the model's reply to any
prompt with `Space`, its thinking shown dimmed above it. Tool calls are left out, and
thinking appears only where the agent kept it readable (pi does; Claude Code mostly
and Codex always store it encrypted, Codex with a short summary).

`Enter` switches to the session's original working directory before launching the
agent, so it opens in the right project. Deleting happens in place: confirm with `y`,
the list reloads, and a footer line reports what was moved.

`n` starts a new session in the chosen directory. A name is passed as `--name` to
Claude Code and pi; for Codex, asession first creates and names the thread through
`codex app-server`, then opens it with `codex resume`.

A rename writes the same record the agent writes for `/rename` (Claude Code) or `/name`
(pi), so the agent shows the new name too. For Codex it asks `codex app-server` to
rename the thread, as Codex's own `/rename` does; that takes a few seconds. Renaming
also makes an ephemeral Claude session permanent. An agent that already has the
session open picks up the name the next time it's opened.

## Ephemeral sessions

`claude` starts a session that is kept; `asession claude` starts one that is gone as
soon as you quit. Anything after `claude` / `pi` / `codex` is passed to the agent
unchanged (`asession claude --model opus`, `asession pi -n scratch`).

**Changed your mind?** `/rename` a Claude session before quitting and it is kept like
a normal one; `asession` prints the `claude --resume <id>` to get back to it.

<details>
<summary>How each agent is handled</summary>

- **pi** has this built in: `asession pi` runs `pi --no-session`, so nothing is ever
  written.
- **Claude Code** only offers non-persistence for `--print` runs, so `asession`
  does it from outside: it starts `claude --session-id <new id>`, follows the id
  Claude records for its process (so a `/clear` mid-session is covered too), and when
  Claude exits it deletes, permanently and without a trash copy:
  - the transcript and its folder under `~/.claude/projects/`
  - `~/.claude/file-history/<id>`, `~/.claude/session-env/<id>`, `~/.claude/todos/<id>*`
  - that session's lines in `~/.claude/history.jsonl` (prompt recall)
  - the project folder itself, if the session created it and left it empty

  Only a name you set counts as "keep" — Claude's automatic titles don't. (pi has no
  equivalent: with `--no-session` nothing is on disk to keep.)

  Cleanup still runs if you press Ctrl-C or Ctrl-\ (those go to Claude) or close the
  terminal. Only sessions that appeared while this Claude ran are erased: one that
  existed before the launch, or that another `claude` started meanwhile, is left
  alone, so `/resume`-ing it from inside an ephemeral session is safe. For the same
  reason `--resume`, `--continue`, `--session-id` and `--fork-session` are refused
  (anything after `--` is passed through untouched).

  If anything can't be removed, `asession` says what and where on stderr, and exits 1
  when Claude itself exited 0. A transcript that isn't a regular file (a symlink) is
  never erased, and a renamed session whose transcript can't be read is kept. Sessions
  that showed up in the same project during the run but can't be told apart from
  another `claude`'s (a `/clear` in the last moment before quitting) are left alone
  and listed with their `claude --resume` commands.
- **Codex** has no such mode for interactive sessions, so `asession codex` creates
  a session through `codex app-server`, opens it with `codex resume <id>`, and when
  Codex exits runs `codex delete --force <id>` (transcript, database row and name
  entries). Everything is deleted, even if you renamed it: Codex names sessions
  itself, so a name doesn't mean you want to keep it. Sessions started from inside
  it (`/new`) or by another `codex` in the same directory are left alone and listed
  with their `codex resume` commands. `--last` is refused, since it would open (and
  then delete) an older session. As with Claude, anything that can't be deleted is
  reported, and `asession` exits 1 when Codex itself exited 0.

</details>

## Safety

- **Nothing is touched until you answer `y`.** Deleted sessions are **moved**, not
  erased, to the agent's own trash folder —
  `~/.claude/deleted-sessions/<timestamp>/<project>/` or
  `~/.pi/agent/deleted-sessions/<timestamp>/<project>/`. Codex sessions are
  archived with `codex archive` (`~/.codex/archived_sessions/`, restored with
  `codex unarchive`; `--purge` runs `codex delete --force`). They disappear from the
  resume list straight away and `asession --restore` puts them back.
  Pass `--purge` when you want them gone permanently.
- **Only `*.jsonl` transcripts are ever listed or touched.** Claude Code's `memory/`
  folders (`MEMORY.md` and friends) and pi's `*.journal` files are never selected and
  never moved.
- **Nothing is written outside `~/.claude` (or `$CLAUDE_CONFIG_DIR`) and `~/.pi`.**
  asession never writes to `~/.codex` (or `$CODEX_HOME`) itself: every change there
  goes through the `codex` CLI, which keeps its database in step.

## Where sessions live

| Agent | Location |
|---|---|
| Claude Code | `~/.claude/projects/<slugified-cwd>/<session-id>.jsonl` |
| pi | `~/.pi/agent/sessions/--<slugified-cwd>--/<timestamp>_<session-id>.jsonl` |
| Codex | `~/.codex/sessions/YYYY/MM/DD/rollout-<timestamp>-<session-id>.jsonl` (uncompressed ones only; `.jsonl.zst` are skipped) |

A missing directory is skipped, so `asession` works with only one agent installed.

## How it works

<details>
<summary>Internals</summary>

- **Discovery** — lists the transcript locations above (`$CLAUDE_CONFIG_DIR/projects`
  and `$CODEX_HOME/sessions` if you've set them). `asession` reads these variables
  the same way the agents do, once at start, and never passes them on: the agents it
  launches see your environment unchanged, so both agree on where sessions live.
- **Labels** — the project folder is a slug of the working directory. Claude turns
  every non-alphanumeric character into a dash (`/home/jane.doe/app` →
  `-home-jane-doe-app`); pi only replaces path separators and wraps it in `--`
  (`--home-jane.doe-app--`). Both are normalised to the same segments, and the prefix
  all your projects share is stripped so the column reads `webapp` rather than
  `home-jane-doe-src-webapp`.
- **Session name** — the agents append a record to the transcript whenever a name
  is set, and the last one wins. Claude Code writes `{"type":"custom-title",…}` for
  `/rename` and `{"type":"ai-title",…}` for its own titles; pi writes
  `{"type":"session_info","name":…}`, where an empty name clears it. The whole file is
  scanned, but only lines containing one of those markers are parsed.
- **Opening prompt** — read by streaming the transcript and stopping at the first
  genuine user message. Claude user turns are `{"type":"user",…}` lines; pi's are
  `{"type":"message","message":{"role":"user",…}}`. Injected context blocks (which
  start with `<`) are skipped.
- **Picker** — [Bubble Tea](https://github.com/charmbracelet/bubbletea). All UI
  state is one model (`internal/tui`): the mode (browsing, searching, confirming a
  delete, renaming) is an enum and each key is a `switch` on it, so the key handling
  is unit tested without a terminal. Previews load in the background and are cached.
  Opening a session `exec`s the agent once the picker has closed.
- **Ephemeral Claude** — while Claude runs, `asession` checks every 200 ms which
  session id Claude records for its process (`~/.claude/sessions/<pid>.json`) and
  which transcripts exist. An id counts as this run's only if its transcript wasn't
  there at the previous check. When Claude exits it erases those (see above); the
  prompt-history rewrite takes an advisory lock on the config folder so several
  ephemeral sessions ending at once don't undo each other, and carries over lines
  other `claude`s append meanwhile.

</details>

## Caveats

- Tested on macOS; Linux uses the same paths and should work. Windows is not
  supported (it relies on POSIX signals and `exec`).
- Ephemeral Claude sessions depend on Claude Code internals: the
  `~/.claude/sessions/<pid>.json` file it uses to record the current session id, and
  the per-session folders listed above. If a Claude Code update changes those, the
  session started by `asession` is still erased, but one begun with `/clear` or a new
  kind of per-session file could survive. If `asession` itself is killed with
  `kill -9`, no cleanup happens.
- The ephemeral cleanup polls, so two timing windows remain: a session another
  `claude` creates and that you `/resume` inside the ephemeral one within 200 ms is
  taken for this run's and erased, and a prompt-history line another `claude` is
  appending at the very moment of the rewrite can be lost.
- `--restore` returns a transcript to the agent and project folder it came from. If
  that project directory is gone, it is recreated.
- Claude Code's own `cleanupPeriodDays` setting in `~/.claude/settings.json` expires
  old transcripts automatically. Use that if you want a blanket age rule; use
  `asession` when you want to choose.

## Contributing

`internal/session` holds everything that doesn't draw the screen (discovery, names,
rename, trash/restore, ephemeral cleanup); `internal/tui` is the picker;
`cmd/asession` is the command line.

```bash
go vet ./... && go test ./...
```

Pushing a `v*` tag releases: GoReleaser builds the binaries, publishes a GitHub
release and updates the cask in [maxtacu/homebrew-tap](https://github.com/maxtacu/homebrew-tap).

The screenshot above uses fake sessions. To regenerate it after a UI change, install
[vhs](https://github.com/charmbracelet/vhs) and run:

```bash
go build -o bin/asession ./cmd/asession && vhs docs/demo/demo.tape
```

## License

[MIT](LICENSE)
