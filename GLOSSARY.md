# asession

Browses, reopens, renames, trashes and restores the sessions that coding
agents keep on disk, and runs sessions that leave nothing behind.

## Language

**Agent**:
A coding-agent program whose **Sessions** asession manages: Claude Code, pi or Codex.
_Avoid_: tool, assistant, provider

**Session**:
One conversation with an **Agent**, kept on disk as a transcript the **Agent** can reopen.
_Avoid_: conversation, chat, thread (except when quoting Codex)

**Name**:
The title a person gave a **Session** in its **Agent** or in asession. Codex also gives every **Session** a **Name** by itself, so for Codex a **Name** says nothing about intent.
_Avoid_: title, label

**Trash**:
The place a deleted **Session** goes so it can be restored.
_Avoid_: archive (except when quoting Codex), bin

**Ephemeral run**:
Running an **Agent** so that every **Session** it creates is erased when the **Agent** exits, with no **Trash** copy.
_Avoid_: temporary session, incognito

**Native no-save**:
An **Agent**'s own mode that never writes a **Session**, so an **Ephemeral run** has nothing to erase.
_Avoid_: dry run

**Kept session**:
A **Session** from an **Ephemeral run** that is not erased because the person named it there.
_Avoid_: saved session

**Unclaimed session**:
A **Session** that appeared during an **Ephemeral run** that asession can't attribute to that run, so it is left alone and reported.
_Avoid_: orphan, leftover
