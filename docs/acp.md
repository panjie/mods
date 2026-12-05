# Editor integration with ACP

Mods can serve the [Agent Client Protocol](https://agentclientprotocol.com)
(ACP) over stdio, so editors such as Zed can use it as a coding agent. The
editor launches `mods --acp` as a subprocess; prompts, streaming output, tool
progress, and approval requests travel as JSON-RPC messages on stdin/stdout.
Diagnostics go to stderr.

```sh
mods --acp
```

Configure your provider first with `mods --config` (or `mods.yml` and the
usual environment variables). ACP does not add an authentication flow: when no
API key is resolvable, `session/new` fails with an `auth_required` error that
points back to `mods --config`.

## Zed

Add a custom agent server to Zed's `settings.json`:

```json
{
  "agent_servers": {
    "Mods": {
      "command": "mods",
      "args": ["--acp"]
    }
  }
}
```

Then pick Mods in the agent panel. Any ACP-compatible client works the same
way: launch `mods --acp` and speak ACP v1 on its stdio.

## Sessions

Each editor conversation is a mods session. The ACP session ID is the mods
session ID, stored in `mods.db` beside ordinary CLI sessions, so conversations
persist across agent restarts and appear in `mods --list-sessions`. The
client's `cwd` becomes the session working directory and the base for relative
paths and review scope. `session/load` replays the stored transcript back to
the editor.

`--acp` requires session saving and manages its own sessions: it cannot be
combined with `--no-save`, `--continue`, `--continue-last`, `--chat`,
`--watch`, or prompt/media arguments. Model, provider, format, thinking,
web-search, skills, and review settings come from the usual configuration and
flags (for example `mods --acp --model NAME`).

## Review and modes

The approval gate is the same one the terminal uses. Command `effect`
declarations, access classification, prepared filesystem targets, and
revalidation all run unchanged; only the decision source moves from the
terminal banner to the editor's permission dialog:

- **Allow once** approves the current call.
- **Full control (this session)** approves the current call and switches the
  session to in-memory full control, exactly like the terminal `F` choice.
  Nothing is persisted; reconnecting resets it.
- **Deny** rejects the call and reports the denial to the model.

Session modes map to review modes and can be switched from the editor at any
time: `auto` (default), `always`, and `never` (full control). Cancelling a turn
in the editor cancels the model request and any running tool, and the turn
ends with the `cancelled` stop reason.

## Prompt content

Mods accepts text, image, and audio content blocks, embedded resources, and
`resource_link` references to local files (`file://` URIs or absolute paths).
Linked text files are inlined as context (bounded to 256 KiB); linked image,
audio, and video files become native media attachments, subject to the same
provider capability checks and size limits as `--image`/`--audio`/`--video`.
Remote resources must be embedded by the client; mods does not fetch arbitrary
URLs as prompt context.

## Tools and MCP

Tool calls run in-process with mods' native tools and configured MCP servers;
the editor's `fs/*` and `terminal/*` capabilities are not used. Tool progress
arrives as `tool_call`/`tool_call_update` notifications with kinds (read, edit,
execute, …) and file locations where applicable.

MCP servers supplied by the client in `session/new`/`session/load` are merged
over the servers in `mods.yml`. Only the stdio transport is supported over ACP
today; `http`/`sse` entries are rejected because mods' MCP configuration cannot
carry their auth headers.

## Limitations

- One model turn runs at a time across the connection; concurrent prompts are
  serialized.
- Interactive credential prompts (sudo askpass, Git credentials) and the
  `request_user_input` tool need a terminal and are unavailable in ACP mode.
- ACP v1 has no video content block; attach video through a local
  `resource_link` instead.
- Protocol v2 (preview) is not implemented; the agent negotiates version 1.
