# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [5.5.0] - 2026-12-27

This release includes the following changes since v5.2.0.

### Added
- Editor integration through the Agent Client Protocol: `mods --acp` serves ACP v1 over stdio for clients such as Zed, including session replay, streaming updates, permission prompts, and session modes while keeping conversations in ordinary mods sessions.
- Native MCP image and audio results within the shared media limits, plus interactive `elicitation/create` consent prompts on bidirectional MCP servers.
- `-s` / `--show-token-usage` now reports interaction statistics: token usage (including cached and reasoning tokens and output throughput), elapsed-time breakdowns, model rounds, tool-call outcomes, retries, and context compactions.
- Richer interactive activity UI: folded thinking summaries, a redesigned status footer, and updated plan panels.

### Changed
- Consecutive tool calls fold into counted summary lines with operation, success, and failure counts; failures stay visible with a short diagnostic, and `Ctrl+O` expands folded activity and thinking.
- Ordered todo lists keep their item numbers when pending steps use `[ ]`/`[x]` task markers, and `todo_write` guidance now requires the model to explain why unfinished steps remain at the end of a turn.
- Streamlined `request_user_input` selection UX and form layout.

### Fixed
- Earlier-turn tool media is folded into source-path references when replaying a saved conversation, preserving the active-turn media budget while retaining original media in session storage.
- Console interrupts now cancel the current turn cleanly and stop chat prompting instead of discarding partial output.
- Windows directory junctions are resolved via kernel final paths.
- `request_user_input` forms support default prefills, enforce multi-field requirements, and render more compactly.

## [5.2.0] - 2026-11-20

This release includes the following changes since v5.1.0.

### Added
- Watch an existing log file or a process launched by mods with `--watch`, with output matching, bounded event collection, time/turn/request limits, and ordinary tool approvals. `watch_control` reports status or stops the current watch.
- Opt-in DeepSeek document OCR (`document_read`), WAV transcription (`audio_transcribe`), and a DeepSeek backend for `web_fetch`, independently of the chat provider.

### Changed
- Opt-in automatic context compaction now runs between complete tool batches, retaining the latest batch and the current user's input. Large summary sources are processed in sequential chunks while preserving the original transcript.
- Simplified chat shortcuts: `Ctrl+S` sends, `Ctrl+V` / `Ctrl+Shift+V` pastes clipboard images, and `Ctrl+X` removes the last image. Removed the `Alt+V` fallback.
- The install task builds stripped release binaries while retaining git version metadata.

### Fixed
- Handle terminal image paste events, including empty bracketed pastes from compatible Windows Terminal versions, and improve image removal in the chat composer.
- Support pasting into password fields in request-input forms.
- Allow watched log files to rotate on Windows, stopping monitoring without reading replacement files.
- Keep command and file-tool guidance within the existing assembled prompt size budgets.

## [5.0.0] - 2026-11-02

This release includes the following changes since v4.5.0.

### Added
- Persistent conversation compaction with `--compact` and opt-in `context-max-bytes`. Summaries are stored separately from the complete original transcript, and `history_read` retrieves archived text evidence after compaction. Compaction runs before user turns, not within a tool loop.
- ChatGPT subscription sign-in and inference through the `chatgpt` provider and configuration wizard.
- Per-call Windows UAC elevation for command tools, with bounded output, cancellation, and ordinary command approval before OS consent.
- **Full control (this session)** in command approvals disables subsequent tool review for the current invocation, including later chat turns, without changing configuration or saving a permission rule.
- Project instructions loaded from `AGENTS.md` now emit a one-time tool-style record (`✓ Project instructions: <path>`) in interactive sessions, so the automatic context load is visible like a skill load. `--no-instructions`, `--minimal`, `--raw`, `--hide-tool-status`, and non-interactive runs stay silent.

### Changed
- Refreshed the interactive UI. `--config` shows a step progress bar, quiet option focus, and a grouped review table; `--chat` shows provider/model/working-directory context; tool status uses short verb labels (`✓ shell  go test ./...  · exit 0`); and command approvals keep a compact, single-row choice menu with a visible cursor.
- Command guidance prefers reads when sufficient, clear reviewable commands, and appropriate pipelines, variables, loops, and scripts. Prompt evaluations cover normal mode with explicit minimal controls, and debug output reports system/tool-definition byte breakdowns backed by assembled-request budget tests.
- Command tools require a model-declared `effect` and nonblank `purpose`. In `auto` and `always`, declared reads run without review and `may_write` calls require one-call approval, including temporary writes. Mods trusts the declaration without independently analyzing effects. Native/MCP reads run without review; their writes retain target-based rules and safe temporary-directory exemptions. `always` ignores saved rules.
- Command reviews show the purpose, normalized working directory, and complete command; long commands remain browsable without a read-every-page approval gate.
- Download reviews no longer repeat the saved session grant as a separate `If A` row; their target rows already show the affected directories and origins.
- Chat invocations reuse MCP transports while refreshing tools and annotations on each turn; failed transports are retired without replaying tool calls.
- Skill catalogs cache bounded metadata and load current instruction bodies on demand. Applicable installed skills must be loaded, and their full applicability descriptions remain available.
- OpenCode Go routing follows the configured gateway protocol, with automatic Responses selection on supported official endpoints.

### Removed
- Removed command-effect analysis, its PowerShell parser bridge, and automatic/manual command simplification. Legacy `command-simplification` and `builtin-tools.shell-read-only-commands` settings are ignored; saved command rules no longer grant permission.
- Removed all bundled skills. Skills are now loaded only from installed skill directories.
- Removed model-based write-target inference. Session write permissions now come from explicit review decisions.

### Fixed
- Mutable filesystem and download tools prepare canonical targets before approval and bind execution to the approved call. Changed targets require fresh preparation and review; continued changes fail closed. `fs_apply_patch` remains scoped to its root.
- Aligned provider tool registration, approval, dispatch, and continuation contracts; unsupported tool media fails explicitly instead of being dropped.
- Improved startup latency by overlapping terminal probing and session lookup and creating Markdown renderers only when needed. Debug output includes startup and first-response timings.
- Fixed Chinese terminal rendering, multiline prompt editing, duplicate streamed/final output, command review pagination, and sensitive activity details. Todo plans with five or fewer items stay expanded.
- CI runs the build/test commands directly, avoiding a Go 1.27 incompatibility in the Task runner's transitive dependencies.
- Windows Git authentication uses bounded pipe buffers to prevent request/response write deadlocks and keeps the pipe open until the helper consumes its response.

## [3.3.0] - 2026-07-06

### Added
- Google model discovery and base-url defaults for the `--config` wizard via provider API listing.
- Always-on phased spinner with per-phase colors for streaming responses.

### Changed
- Renamed `--reasoning`/`-r` to `--think`/`-t` and unified the think toggle to a boolean (`true`/`false`).
- Merged `--format-as` into `--format` as a valued flag (deprecating the old boolean format).
- Simplified web-search CLI flags and improved config wizard UX.
- Renamed `detect` review mode to `auto`.

### Removed
- Removed Cohere provider support.
- Removed `--quiet`/`-q`, `--title`, and `--theme` flags.

### Fixed
- Enforced `response_format` for all OpenAI-compatible providers to avoid model-side schema drift.
- Gracefully handle invalid config values instead of failing entirely.
- Classify PowerShell cwd-prefixed read-only commands correctly.
- Preserve `thought_signature` across Google/Gemini tool-call turns.
- Do not hide editor window on Windows when opening the external editor.
- Prefer PowerShell 7 and surface LLM classification reason in shell review prompts.
- Fixed config wizard border width.

## [3.2.0] - 2026-07-05

### Removed
- Dropped the unused `--temp`, `--topp`, `--topk`, and `--stop` flags, their config keys/env vars, and the matching provider request fields. mods no longer sends any sampling temperature, top-p, top-k, or stop sequences on model requests, so providers now use their own defaults. (`proto.Request.Temperature` is retained internally for the shell classifier, which pins it to `0` for deterministic classification.)

### Fixed
- Windows `shell_run` now classifies under the same Windows PowerShell 5.1 grammar that executes it, closing a classifier/executor divergence where PS7-only operators (`&&`, `||`, `??`) could bypass the read-only fast-path under a `pwsh.exe` classifier but then fail under the `powershell.exe` executor.
- Legacy session-schema migration now runs in a single transaction, and default-storage relocation moves WAL/-shm companions before the main DB to avoid orphaning uncheckpointed approval rules.

## [3.0.0] - 2026-07-03

### Added
- Directory-centric approval matrix shared by filesystem and shell tools, including read/write-scoped `DirAllow` rules.
- AST-based POSIX shell and PowerShell read-only classifiers, with PowerShell path extraction for review summaries and approvals.
- Google/Gemini function-calling support and Anthropic-compatible provider routing via `api-type: anthropic`.
- Configurable runtime prompt catalog with `prompts` settings and `mods --list-prompts`.
- Shell command result blocks, review operation summaries, and GoReleaser-based tagged release automation with Homebrew tap updates.

### Changed
- Windows tool guidance now prefers `powershell_run` and PS 5.1-compatible syntax.
- `mods --config` can discover models from provider APIs and handles Anthropic-compatible base URLs more consistently.
- `-c` now maps to `--continue-last`; `-C` now maps to `--continue <title>`.
- Built-in identity/help guidance was expanded so models can answer more mods usage and configuration questions.
- Approval and path authorization now pass approved external directories through context before tool execution.

### Fixed
- Hardened MCP subprocess environment filtering, remote MCP URL validation, patch path validation, and temporary-directory checks.
- Fixed Gemini streaming/history handling, Cohere nil stream/tail message panics, and config error fallback behavior.
- Fixed model discovery edge cases, configured API key error labels, provider routing overrides, and shell external path expansion.
- Fixed XDG install-path detection to honor only `XDG_BIN_HOME` or `XDG=1`.
- Stabilized release-prep tests against environment leakage and platform-specific temp directory behavior.

## [2.5.0] - 2026-06-27

### Added
- Interactive setup wizard (`mods --config`) and first-run configuration.
- Continuous chat mode for longer interactive sessions.
- Mods identity system prompt so models understand the CLI and tools.
- Filesystem tools (`fs_read` / `fs_write` / `fs_list` / `fs_stat`).
- Plan mode improvements: multi-proposal selection, local shell classification.
- Configurable `web-search-api-key-env` (default `TAVILY_API_KEY`).
- Clipboard image shorthand flag and nightly release automation.

### Changed
- Config precedence: CLI flags > mods.yml > MODS_* env > defaults.
- Custom OpenAI endpoints now configured via wizard / mods.yml, not env auto-discovery.
- Tool approval moved from command prefix matching to directory-scoped grants (`DirAllow`).
- Build system from Mage to Taskfile; reasoning controls now actively enable/disable per provider.

### Fixed
- `-T` reasoning respected in plan mode; loading animation suppressed in debug mode.
- Cached output / config path flushing, CLI input validation before provider calls.
- Config wizard navigation, base URL handling, and Shift+Tab support.

## [2.0.0] - 2026-06-13

### Added
- Plan mode (`--plan` / `-p`) for task planning before execution.
- Reasoning configuration per provider, including DeepSeek and Chinese provider templates.
- `-T` short flag for reasoning-on-by-default, model-level extra params for API customization.
- Arrow key navigation for approval prompts.

### Changed
- Module renamed from `github.com/charmbracelet/mods` to `github.com/panjie/mods`.
- Removed `--prompt` / `--prompt-args` flags; updated to latest provider models.
- CLI help surface reduced and README rewritten to showcase agent capabilities.

### Fixed
- Security gaps in patch, Google auth, and web search providers.
- Cache atomic writes, flag parsing errors, and tool support edge cases.

## [1.0.1] - 2026-06-10

### Added
- Shell detection for non-POSIX shells, and conversation-scoped approval rules.
- Direct PowerShell tool on Windows; config entries for new settings.

### Changed
- Build system from Makefile to Mage with XDG-compliant install targets.
- CLI internals moved under `internal/` packages.
- Newline key binding changed to Ctrl+J in the prompt editor.
- Shell classifier switched to LLM-only for reliability.

### Fixed
- Nil pointer panic in Google stream on API failure; mutex copy, config permissions, nil DB guard.
- Windows: cmd.exe output decoded from system ACP to UTF-8; non-zero exit codes treated as successful tool calls.
- Glamour init error handling; harden shell approval chain and concurrency safety.

## [1.0.0] - 2026-06-09

### Added
- Unified `--reasoning` option with auto mode and thinking debug output.
- Tool execution review with configurable shell safety heuristics.
- LLM-based shell command classification for mutable review.
- Pipeline mode for non-interactive usage; status line between tool calls.

### Changed
- Shell safety review uses LLM classification instead of static heuristics.
- DuckDuckGo as default web search engine; config split into client factory.
- Help flags sorted alphabetically.

### Fixed
- Azure OpenAI (non-AD) support; concurrent access and error handling bugs.
- Review deadlock in pipe mode and Ctrl+C deadlock on review channel.
- Cross-platform compatibility; glamour newline collapsing; empty LLM response due to low MaxTokens.

[Unreleased]: https://github.com/panjie/mods/compare/v5.5.0...HEAD
[5.5.0]: https://github.com/panjie/mods/compare/v5.2.0...v5.5.0
[5.2.0]: https://github.com/panjie/mods/compare/v5.1.0...v5.2.0
[5.0.0]: https://github.com/panjie/mods/compare/v4.5.0...v5.0.0
[3.2.0]: https://github.com/panjie/mods/compare/v3.0.0...v3.2.0
[3.0.0]: https://github.com/panjie/mods/compare/v2.5.0...v3.0.0
[2.5.0]: https://github.com/panjie/mods/compare/v2.0.0...v2.5.0
[2.0.0]: https://github.com/panjie/mods/compare/v1.0.1...v2.0.0
[1.0.1]: https://github.com/panjie/mods/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/panjie/mods/releases/tag/v1.0.0
