#!/usr/bin/env bash
# Writes fake Claude Code, pi and Codex sessions under $1 (a throwaway HOME)
# so the README screenshot never shows real prompts.
set -euo pipefail

home=${1:?usage: seed.sh <fake-home>}
rm -rf "$home"
src="$home/src"

# claude <project> <id> <mtime YYYYmmddHHMM> <title> <prompt>...
claude() {
	local project=$1 id=$2 when=$3 title=$4
	shift 4
	local cwd="$src/$project"
	local dir="$home/.claude/projects/$(echo "$cwd" | tr '/.' '--')"
	mkdir -p "$dir" "$cwd"
	local f="$dir/$id.jsonl"
	for p in "$@"; do
		printf '{"type":"user","cwd":"%s","message":{"content":"%s"}}\n' "$cwd" "$p" >>"$f"
		printf '{"type":"assistant","message":{"content":"ok"}}\n' >>"$f"
	done
	[ -n "$title" ] && printf '{"type":"ai-title","aiTitle":"%s"}\n' "$title" >>"$f"
	touch -t "$when" "$f"
}

# pi <project> <id> <mtime> <name> <prompt>...
pi() {
	local project=$1 id=$2 when=$3 name=$4
	shift 4
	local cwd="$src/$project"
	local dir="$home/.pi/agent/sessions/--$(echo "${cwd#/}" | tr '/' '-')--"
	mkdir -p "$dir" "$cwd"
	local f="$dir/2026-11-01T00-00-00-000Z_$id.jsonl"
	printf '{"type":"session","id":"%s","cwd":"%s"}\n' "$id" "$cwd" >"$f"
	for p in "$@"; do
		printf '{"type":"message","message":{"role":"user","content":[{"type":"text","text":"%s"}]}}\n' "$p" >>"$f"
	done
	[ -n "$name" ] && printf '{"type":"session_info","id":"i1","name":"%s"}\n' "$name" >>"$f"
	touch -t "$when" "$f"
}

# codex <project> <id> <mtime> <prompt>...
codex() {
	local project=$1 id=$2 when=$3
	shift 3
	local cwd="$src/$project"
	local dir="$home/.codex/sessions/2026/11/20"
	mkdir -p "$dir" "$cwd"
	local f="$dir/rollout-2026-11-20T10-00-00-$id.jsonl"
	printf '{"type":"session_meta","payload":{"id":"%s","cwd":"%s"}}\n' "$id" "$cwd" >"$f"
	for p in "$@"; do
		printf '{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":"%s"}}}\n' "$p" >>"$f"
	done
	touch -t "$when" "$f"
}

# pad <session-id> <KB>: grows a transcript to a realistic size, keeping its mtime
pad() {
	local f
	f=$(find "$home" -name "*$1*.jsonl")
	touch -r "$f" "$f.mtime"
	printf '{"type":"filler","text":"%s"}\n' "$(head -c "$(($2 * 1024))" /dev/zero | tr '\0' x)" >>"$f"
	touch -r "$f.mtime" "$f"
	rm "$f.mtime"
}

claude webapp d1d696b2-0000-4000-8000-000000000001 202611260955 "" \
	"login form submits twice?" "add a regression test for it"
claude webapp 690983fb-0000-4000-8000-000000000002 202611251740 "Dark mode toggle" \
	"add a dark mode toggle to the settings page" "persist it in localStorage" "match the system theme on first load"
pi homelab 01a1fb4d-0000-4000-8000-000000000003 202611251212 "" \
	"postgres compose with backups"
codex api-server 7c2e91aa-0000-4000-8000-000000000004 202611241608 \
	"why is /search p99 at 1.2s?"
claude api-server a55a7ccb-0000-4000-8000-000000000005 202611231418 "HTTP client retry logic" \
	"explain the retry logic in the HTTP client" "make backoff jittered"
pi dotfiles 4b0f2d19-0000-4000-8000-000000000006 202611221030 "nvim lsp setup" \
	"set up gopls and rust-analyzer in my neovim config"
claude infra 9e8d7c6b-0000-4000-8000-000000000007 202611200915 "Terraform state move" \
	"move the s3 bucket into its own terraform module without recreating it"
codex webapp 3f5a1b2c-0000-4000-8000-000000000008 202611181844 \
	"bump react to 19"
claude blog 5d4c3b2a-0000-4000-8000-000000000009 202611141122 "" \
	"blog post title ideas"

pad d1d696b2 820
pad 690983fb 8200
pad 01a1fb4d 710
pad 7c2e91aa 2400
pad a55a7ccb 6450
pad 4b0f2d19 1300
pad 9e8d7c6b 3900
pad 3f5a1b2c 5100
pad 5d4c3b2a 90
