package config

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	stdstrings "strings"
	"text/template"
	"time"

	"github.com/adrg/xdg"
	"github.com/caarlos0/env/v9"
	"github.com/panjie/mods/internal/pathutil"
	"github.com/panjie/mods/internal/prompts"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/providerinfo"
	"github.com/panjie/mods/internal/textutil"
	"github.com/panjie/mods/internal/tools"
	"gopkg.in/yaml.v3"
)

const (
	// DefaultWebSearchProvider is the provider selected when web search is
	// enabled without an explicit provider.
	DefaultWebSearchProvider = "tavily"
	// DefaultWebSearchAPIKeyEnv is the canonical environment-variable name
	// consulted when WebSearchAPIKeyEnv is unset. It is referenced from
	// Ensure / applyDefaults and the configuration wizard so the literal
	// cannot drift between call sites.
	DefaultWebSearchAPIKeyEnv = "TAVILY_API_KEY"
)

//go:embed config_template.yml
var configTemplate string

const (
	defaultMarkdownFormatText = prompts.MarkdownFormat
	defaultJSONFormatText     = prompts.JSONFormat
	MinimalSystemPrompt       = prompts.Minimal
	ToolSelectionRules        = prompts.ToolSelection
)

// ReviewMode controls whether mods prompts for confirmation before executing tools.
type ReviewMode string

const (
	ReviewNever  ReviewMode = "never"
	ReviewAuto   ReviewMode = "auto"
	ReviewAlways ReviewMode = "always"
)

var Help = map[string]string{
	"api":                "Select a configured API provider",
	"apis":               "Aliases and endpoints for OpenAI compatible REST API",
	"default-api":        "Active provider name configured under apis",
	"default-model":      "Default model name or alias configured under the active provider",
	"api-type":           "Wire protocol for a custom provider, overriding name-based routing: openai (default), anthropic, ollama, google, or azure. Use 'anthropic' for any endpoint that speaks the Anthropic Messages API",
	"http-proxy":         "HTTP proxy to use for API requests",
	"model":              "Select a model name or alias under the selected API provider",
	"format":             "Ask for the response to be formatted (markdown, json, or a custom format-text key); bare -f defaults to markdown",
	"format-text":        "Text to append when using the -f flag",
	"minimal":            "Output only the final result, optimized for pipelines",
	"role":               "System role to use",
	"roles":              "List of predefined system messages that can be used as roles",
	"list-roles":         "List the roles defined in your configuration file",
	"list-prompts":       "List built-in prompts and prompt templates",
	"list-skills":        "List installed skills from the configured skills directories",
	"prompts":            "Override built-in runtime prompts; empty values use the built-in defaults",
	"raw":                "Render output as raw text when connected to a TTY",
	"hide-tool-status":   "Hide tool status: the running-operation label and the compact one-line result emitted for each completed tool call (the spinner stays visible)",
	"hide-chat-path":     "Hide the working directory in the interactive chat banner (useful when sharing your screen)",
	"show-token-usage":   "Show interaction statistics (token usage, elapsed time, model rounds, and tool calls) after each interaction",
	"help":               "Show Help and exit",
	"version":            "Show version and exit",
	"max-retries":        "Maximum number of times to retry API calls",
	"no-instructions":    "Disable auto-loading AGENTS.md from the current working directory as project context",
	"compact":            "Summarize older conversation context before this request, retaining recent turns and saving the complete transcript",
	"context-max-bytes":  "Automatically compact before turns and between complete tool batches when conversation JSON exceeds this many bytes; 0 disables (not a token or model context limit)",
	"word-wrap":          "Wrap output at a specific width (0 disables wrapping, default)",
	"settings":           "Open settings in your $EDITOR, or recursively merge a YAML mapping into the settings file",
	"config":             "Interactive setup wizard for provider, model, API key, and tools",
	"dirs":               "Print the directories in which mods store its data",
	"reset-settings":     "Backup your old settings file and reset everything to the defaults",
	"continue":           "Resume a saved session by ID or title",
	"continue-last":      "Resume the most recent saved session",
	"no-save":            "Disable saving and resuming sessions",
	"watch":              "Monitor file:PATH or process, driving serial model turns until stopped (requires session saving)",
	"watch-match":        "Regular expression triggering on new output; empty matches any output; process completion always triggers",
	"watch-timeout":      "Maximum watch invocation duration, including actions (default 30m)",
	"watch-max-requests": "Maximum provider rounds across setup, actions and summaries; transport retries use max-retries (default 100)",
	"watch-max-turns":    "Maximum model turns including setup (default 10)",
	"chat":               "Start a continuous session; press Ctrl+C to quit",
	"acp":                "Serve the Agent Client Protocol over stdio for editors such as Zed (requires session saving)",
	"list-sessions":      "Interactively browse, view, and delete saved sessions",
	"theme":              "Theme to use in interactive forms and panels; valid choices are charm, catppuccin, dracula, and base16",
	"nerd-font-glyphs":   "Use Nerd Font icons for radio/checkbox markers and status glyphs; requires a Nerd Font terminal font",
	"editor":             "Edit the prompt in your $EDITOR; only taken into account if no other args and if STDIN is a TTY",
	"mcp-servers":        "MCP Servers configurations",

	"list-mcps":                  "List all available MCP servers",
	"list-tools":                 "List all available tools (built-in and MCP), with built-in tools annotated",
	"mcp-timeout":                "Timeout for MCP server calls, defaults to 15 seconds",
	"builtin-tools":              "Native tool configuration for filesystem and shell tools",
	"deepseek-tools":             "Enable paid document_read OCR and audio_transcribe tools for any chat model (uploads local files to DeepSeek; disabled by default)",
	"deepseek-tools-api-key":     "API key for standalone DeepSeek OCR, ASR and Fetch services",
	"deepseek-tools-api-key-env": "Environment variable for standalone DeepSeek services (default DEEPSEEK_API_KEY)",
	"web-fetch-provider":         "Web fetch backend: local (default) or paid deepseek",
	"web-search":                 "Enable or disable the web_search tool (disabled by default)",
	"web-search-provider":        "Web search provider: tavily (default), deepseek, or custom",
	"web-search-api-key":         "API key for the web search provider (required for tavily and deepseek)",
	"web-search-api-key-env":     "Environment variable name that holds the web search API key (defaults to " + DefaultWebSearchAPIKeyEnv + "; set DEEPSEEK_API_KEY for deepseek)",
	"video":                      "Attach a short H.264 MP4 video with optional AAC audio (repeatable); requires a supported video model",
	"audio":                      "Attach a WAV or MP3 recording (repeatable); requires a supported audio model",
	"image":                      "Attach PNG, JPG, GIF, or WebP images; repeatable or comma-separated paths",
	"stdin-image":                "Treat piped stdin input as raw image data instead of text",
	"clipboard-image":            "Attach the current image in the system clipboard to the prompt",
	"debug":                      "Enable debug mode to print execution steps, tool calls, and request details",
	"think":                      "Enable extended thinking for supported models; thinking-type can override provider defaults",
	"review-mode":                "Write review mode: auto = use session permissions (default); always = ask each time; never = disable review",
	"no-review":                  "Disable tool review; shorthand for --review-mode=never",
	"skills-dirs":                "Set installed skill directories (repeatable); omit DIR to print effective directories.",

	"prompts.identity":       "Override the built-in runtime safety identity prompt; empty uses the built-in default",
	"prompts.workflow":       "Override the built-in workflow prompt (skills, planning, diagnosis, verification, self-help); empty uses the built-in default",
	"prompts.tool-selection": "Override tool-selection guidance; empty uses capability-filtered defaults",

	"builtin-tools.filesystem":    "When to expose native filesystem tools: auto, true, or false",
	"builtin-tools.shell":         "Enable the native shell execution tool",
	"builtin-tools.shell-timeout": "Default timeout for shell and process_run commands; per-call timeout_ms may override it in either direction",

	"mcp-servers.<server>.type":         "MCP transport type: stdio, sse, or http",
	"mcp-servers.<server>.command":      "Command used to start a stdio MCP server",
	"mcp-servers.<server>.env":          "Environment assignments explicitly forwarded to an MCP server",
	"mcp-servers.<server>.args":         "Arguments passed to a stdio MCP server command",
	"mcp-servers.<server>.url":          "Endpoint URL for an SSE or HTTP MCP server",
	"mcp-servers.<server>.pass-env-all": "Forward the entire parent environment to a trusted stdio MCP server",

	"apis.<provider>.api-key":          "Provider API key; prefer api-key-env. For github-copilot this stores the GitHub device-flow token written by --config",
	"apis.<provider>.api-key-env":      "Environment variable containing the provider API key",
	"apis.<provider>.api-key-cmd":      "Shell command that resolves the provider API key at runtime",
	"apis.<provider>.version":          "Provider API version when required by the adapter",
	"apis.<provider>.base-url":         "Provider API endpoint",
	"apis.<provider>.models":           "Models configured for this provider",
	"apis.<provider>.user":             "Provider-specific user or Azure deployment identifier",
	"apis.<provider>.api-type":         "Wire protocol used by this provider",
	"apis.<provider>.provider-profile": "Provider request dialect: openai, deepseek, qwen, glm, kimi, minimax, or chatgpt (built-in subscription provider only)",

	"apis.<provider>.models.<model>.aliases":              "Alternative names that select this model",
	"apis.<provider>.models.<model>.fallback":             "Fallback model used after a provider failure",
	"apis.<provider>.models.<model>.endpoint":             "Endpoint route for this model: responses or chat-completions; GitHub Copilot discovery may also report messages",
	"apis.<provider>.models.<model>.provider-profile":     "Optional model-level provider dialect override",
	"apis.<provider>.models.<model>.thinking-budget":      "Manual reasoning token budget; Anthropic uses it only with thinking-type enabled",
	"apis.<provider>.models.<model>.extra-params":         "Additional provider request fields for this model; Responses endpoints use Responses fields, compatible chat endpoints use Chat Completions fields",
	"apis.<provider>.models.<model>.thinking-type":        "Provider-specific thinking mode override; Anthropic supports adaptive, enabled, or disabled",
	"apis.<provider>.models.<model>.thought-fields":       "Stream fields inspected for reasoning content",
	"apis.<provider>.models.<model>.think-tag":            "Inline tag used to extract reasoning content",
	"apis.<provider>.models.<model>.reasoning-effort":     "Reasoning effort sent when thinking is enabled; Anthropic adaptive mode maps it to output_config.effort",
	"apis.<provider>.models.<model>.reasoning-effort-off": "Reasoning effort sent when thinking is disabled; overrides model-aware defaults",
}

// Model represents the LLM model used in the API call.
type Model struct {
	Name string
	API  string
	// Protocol is resolved at runtime from api-type and never persisted.
	Protocol string `yaml:"-"`
	// ProviderProfile selects provider-specific request semantics. It may be
	// configured per model and is normalized during model resolution.
	ProviderProfile string         `yaml:"provider-profile,omitempty"`
	Aliases         []string       `yaml:"aliases"`
	Fallback        string         `yaml:"fallback"`
	Endpoint        string         `yaml:"endpoint,omitempty"`
	ThinkingBudget  int            `yaml:"thinking-budget,omitempty"`
	ExtraParams     map[string]any `yaml:"extra-params,omitempty"`
	// ThinkingType overrides the provider default value used by -t / --think.
	// Custom OpenAI-compatible providers can set it to opt into thinking.type.
	ThinkingType string `yaml:"thinking-type,omitempty"`
	// ThinkFields overrides the list of delta fields consulted for
	// reasoning/thinking content extraction. Defaults to
	// [reasoning_content, reasoning, thinking, thinking_content].
	ThinkFields []string `yaml:"thought-fields,omitempty"`
	// ThinkTag overrides the inline reasoning tag name. Defaults to "think"
	// (rendered as <think>...</think>). Only consulted when thinking is on.
	ThinkTag string `yaml:"think-tag,omitempty"`
	// ReasoningEffort is the target reasoning_effort value when thinking
	// is enabled. Defaults to "medium".
	ReasoningEffort string `yaml:"reasoning-effort,omitempty"`
	// ReasoningEffortOff overrides the model-aware reasoning_effort value sent
	// when thinking is disabled. Empty uses the built-in model policy.
	ReasoningEffortOff string `yaml:"reasoning-effort-off,omitempty"`
}

// API represents an API endpoint and its models.
type API struct {
	Name      string
	APIKey    string           `yaml:"api-key"`
	APIKeyEnv string           `yaml:"api-key-env"`
	APIKeyCmd string           `yaml:"api-key-cmd"`
	Version   string           `yaml:"version"`
	BaseURL   string           `yaml:"base-url"`
	Models    map[string]Model `yaml:"models"`
	User      string           `yaml:"user"`
	// APIType declares the wire protocol a custom provider speaks, overriding
	// name-based routing. When empty, mods routes by the provider name and
	// defaults unknown names to the OpenAI-compatible adapter. Set this to
	// "anthropic" for any endpoint that implements the Anthropic Messages API,
	// or one of "openai", "ollama", "google", "azure".
	APIType string `yaml:"api-type,omitempty"`
	// ProviderProfile supplies the default request dialect for models on this
	// endpoint. A model-level value takes precedence.
	ProviderProfile string `yaml:"provider-profile,omitempty"`
}

// APIs is a type alias to allow custom YAML decoding.
type APIs []API

// UnmarshalYAML implements sorted API YAML decoding.
func (apis *APIs) UnmarshalYAML(node *yaml.Node) error {
	for i := 0; i < len(node.Content); i += 2 {
		var api API
		if err := node.Content[i+1].Decode(&api); err != nil {
			return fmt.Errorf("error decoding YAML file: %s", err)
		}
		api.Name = node.Content[i].Value
		*apis = append(*apis, api)
	}
	return nil
}

// FormatText is a map[format]formatting_text.
type FormatText map[string]string

// UnmarshalYAML conforms with yaml.Unmarshaler.
func (ft *FormatText) UnmarshalYAML(unmarshal func(any) error) error {
	var text string
	if err := unmarshal(&text); err != nil {
		var formats map[string]string
		if err := unmarshal(&formats); err != nil {
			return err
		}
		*ft = (FormatText)(formats)
		return nil
	}

	*ft = map[string]string{
		"markdown": text,
	}
	return nil
}

// PersistentConfig holds configuration that is persisted to the YAML settings
// file and loaded from environment variables. It is embedded in Config so all
// fields are promoted and accessible directly on Config.
type PersistentConfig struct {
	API                    string     `yaml:"default-api" env:"API"`
	Model                  string     `yaml:"default-model" env:"MODEL"`
	Format                 string     `yaml:"format" env:"FORMAT"`
	FormatText             FormatText `yaml:"format-text"`
	Minimal                bool       `yaml:"minimal" env:"MINIMAL"`
	Raw                    bool       `yaml:"raw" env:"RAW"`
	HideToolStatus         bool       `yaml:"hide-tool-status" env:"HIDE_TOOL_STATUS"`
	HideChatPath           bool       `yaml:"hide-chat-path" env:"HIDE_CHAT_PATH"`
	ShowTokenUsage         bool       `yaml:"show-token-usage" env:"SHOW_TOKEN_USAGE"`
	NoInstructions         bool       `yaml:"no-instructions" env:"NO_INSTRUCTIONS"`
	MaxRetries             int        `yaml:"max-retries" env:"MAX_RETRIES"`
	ContextMaxBytes        int        `yaml:"context-max-bytes" env:"CONTEXT_MAX_BYTES"`
	WordWrap               int        `yaml:"word-wrap" env:"WORD_WRAP"`
	HTTPProxy              string     `yaml:"http-proxy" env:"HTTP_PROXY"`
	APIs                   APIs       `yaml:"apis"`
	Role                   string     `yaml:"role" env:"ROLE"`
	Roles                  map[string][]string
	Prompts                PromptConfig `yaml:"prompts"`
	Theme                  string
	NerdFontGlyphs         bool                       `yaml:"nerd-font-glyphs" env:"NERD_FONT_GLYPHS"`
	MCPServers             map[string]MCPServerConfig `yaml:"mcp-servers"`
	MCPTimeout             time.Duration              `yaml:"mcp-timeout" env:"MCP_TIMEOUT"`
	BuiltinTools           BuiltinToolsConfig         `yaml:"builtin-tools"`
	DeepSeekTools          bool                       `yaml:"deepseek-tools" env:"DEEPSEEK_TOOLS"`
	DeepSeekToolsAPIKey    string                     `yaml:"deepseek-tools-api-key" env:"DEEPSEEK_TOOLS_API_KEY"`
	DeepSeekToolsAPIKeyEnv string                     `yaml:"deepseek-tools-api-key-env"`
	WebFetchProvider       string                     `yaml:"web-fetch-provider" env:"WEB_FETCH_PROVIDER"`
	WebSearch              bool                       `yaml:"web-search" env:"WEB_SEARCH"`
	WebSearchProvider      string                     `yaml:"web-search-provider" env:"WEB_SEARCH_PROVIDER"`
	WebSearchAPIKey        string                     `yaml:"web-search-api-key" env:"WEB_SEARCH_API_KEY"`
	WebSearchAPIKeyEnv     string                     `yaml:"web-search-api-key-env"`
	Think                  bool                       `yaml:"think" env:"THINK"`
	ReviewMode             ReviewMode                 `yaml:"review-mode" env:"REVIEW_MODE"`
	SkillsDirs             []string                   `yaml:"skills-dirs"`

	// Deprecated: retained for YAML backward compatibility; no longer read at runtime.
	System string `yaml:"system"`
	Debug  bool   `yaml:"debug" env:"DEBUG"`
}

// Config holds the full application configuration. PersistentConfig is embedded
// so that all persisted fields are promoted and accessible directly on Config.
// The remaining fields are CLI-only flags or computed runtime state.
type Config struct {
	WatchMaxRequests int    `yaml:"-" env:"-"`
	Watch            string `yaml:"-" env:"-"`
	WatchMatch       string `yaml:"-" env:"-"`
	WatchTimeout     string `yaml:"-" env:"-"`
	WatchMaxTurns    int    `yaml:"-" env:"-"`
	Compact          bool   `yaml:"-" env:"-"`
	ChatGPTAuth      string `yaml:"-"`
	// WorkingDir is runtime execution context, never a persistent setting. Empty uses os.Getwd.
	WorkingDir string `yaml:"-"`

	PersistentConfig `yaml:",inline"`

	// CLI-flag-only fields (one-shot operations, never persisted).
	Chat           bool
	ACP            bool
	ShowHelp       bool
	ResetSettings  bool
	Version        bool
	Settings       bool
	SettingsImport bool
	SettingsYAML   string
	ConfigSetup    bool
	Dirs           bool
	ContinueLast   bool
	Continue       string
	List           bool
	ListRoles      bool
	ListPrompts    bool
	ListSkills     bool
	MCPList        bool
	MCPListTools   bool
	Video          []string                `yaml:"-" env:"-"`
	Audio          []string                `yaml:"-" env:"-"`
	Images         []string                `yaml:"-" env:"-"`
	StdinImage     bool                    `yaml:"-" env:"-"`
	Media          []proto.MediaAttachment `yaml:"-" env:"-"`
	ClipboardImage bool                    `yaml:"-" env:"-"`

	NoSave bool

	// Runtime state (computed internally, never persisted).
	Prefix                                                   string
	SettingsPath                                             string
	SettingsExisted                                          bool
	User                                                     string
	OpenEditor                                               bool
	InteractiveTTYAvailable                                  bool
	SessionDir                                               string
	PortableDir                                              string
	SessionReadFromID, SessionWriteToID, SessionWriteToTitle string
	// ProjectInstructionsNoticeShown records the one-time AGENTS.md load
	// announcement so later turns and chat invocations stay quiet.
	ProjectInstructionsNoticeShown bool `yaml:"-"`
}

// PromptConfig holds user overrides for built-in runtime prompts.
type PromptConfig struct {
	Identity      string `yaml:"identity"`
	Workflow      string `yaml:"workflow"`
	ToolSelection string `yaml:"tool-selection"`
}

func (p PromptConfig) Value(key string) string {
	switch key {
	case prompts.KeyIdentity:
		return p.Identity
	case prompts.KeyWorkflow:
		return p.Workflow
	case prompts.KeyToolSelection:
		return p.ToolSelection
	default:
		return ""
	}
}

// WorkingDir describes the process working directory in normalized forms.
type WorkingDir struct {
	Canonical string
	Display   string
}

func (c Config) ResolveWorkingDir() WorkingDir {
	input := c.WorkingDir
	abs := ""
	if c.WorkingDir != "" {
		if resolved, err := filepath.Abs(c.WorkingDir); err == nil {
			abs = resolved
		}
	} else if cwd, err := os.Getwd(); err == nil {
		input = cwd
		abs = cwd
	}
	if abs == "" {
		abs = input
	}
	canonical := filepath.Clean(abs)
	if eval, err := pathutil.EvalSymlinks(canonical); err == nil {
		canonical = eval
	}
	return WorkingDir{
		Canonical: canonical,
		Display:   filepath.Clean(abs),
	}
}

// BuiltinToolsConfig controls native tools implemented by mods.
type BuiltinToolsConfig struct {
	Filesystem   FilesystemMode `yaml:"filesystem"`
	Shell        bool           `yaml:"shell"`
	ShellTimeout time.Duration  `yaml:"shell-timeout"`
}

// FilesystemMode controls when native filesystem tools are exposed.
type FilesystemMode string

const (
	FilesystemAuto   FilesystemMode = "auto"
	FilesystemAlways FilesystemMode = "true"
	FilesystemNever  FilesystemMode = "false"
)

// UnmarshalYAML accepts both the new string modes and old boolean values.
// Invalid values cause a warning and preserve the legacy "true" fallback.
func (m *FilesystemMode) UnmarshalYAML(node *yaml.Node) error {
	if node.Tag == "!!bool" {
		var enabled bool
		if err := node.Decode(&enabled); err != nil {
			return err
		}
		if enabled {
			*m = FilesystemAlways
		} else {
			*m = FilesystemNever
		}
		return nil
	}

	var value string
	if err := node.Decode(&value); err != nil {
		return err
	}
	mode, err := parseFilesystemMode(value)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: invalid builtin-tools.filesystem %q, defaulting to \"true\"\n", value)
		*m = FilesystemAlways
		return nil
	}
	*m = mode
	return nil
}

func parseFilesystemMode(value string) (FilesystemMode, error) {
	value = stdstrings.ToLower(stdstrings.TrimSpace(value))
	switch value {
	case "", "auto":
		return FilesystemAuto, nil
	case "true", "always", "on":
		return FilesystemAlways, nil
	case "false", "never", "off":
		return FilesystemNever, nil
	default:
		return "", fmt.Errorf("invalid builtin-tools.filesystem mode %q, expected auto, true, or false", value)
	}
}

// MCPServerConfig holds configuration for an MCP server.
type MCPServerConfig struct {
	Type    string   `yaml:"type"`
	Command string   `yaml:"command"`
	Env     []string `yaml:"env"`
	Args    []string `yaml:"args"`
	URL     string   `yaml:"url"`
	// PassEnvAll restores the legacy behaviour of forwarding the entire
	// parent process environment (including OPENAI_API_KEY, AWS_*,
	// GITHUB_TOKEN, ...) to the MCP subprocess. The default is to filter
	// out variables that commonly carry secrets so a third-party MCP
	// package cannot exfiltrate them. Users who deliberately want to
	// share their full environment with a trusted server can set this
	// to true; secrets only the server needs are otherwise listed
	// explicitly via the Env field.
	PassEnvAll bool `yaml:"pass-env-all"`
}

func Ensure() (Config, error) {
	// fallback is the Config returned on every error path. Callers such as
	// the --settings / --config wizards continue to use the returned value
	// after a partial failure, so it must satisfy the invariants those
	// callers rely on: SettingsPath is filled in as soon as it is known,
	// SessionDir always has the fixed session storage path, and every other
	// field carries its Default() value rather than the zero value.
	fallback := Default()
	c := Default()
	applySessionDirDefault(&c)
	applySessionDirDefault(&fallback)
	applySkillsDirsDefault(&c)
	applySkillsDirsDefault(&fallback)

	sp, err := settingsFilePath()
	if err != nil {
		return fallback, modsError{Err: err, ReasonText: "Could not find settings path."}
	}
	c.SettingsPath = sp
	fallback.SettingsPath = sp
	if portableActive() {
		exeDir := executableDir()
		c.PortableDir = exeDir
		fallback.PortableDir = exeDir
	}

	dir := filepath.Dir(sp)
	if dirErr := os.MkdirAll(dir, 0o700); dirErr != nil { //nolint:mnd
		return fallback, modsError{Err: dirErr, ReasonText: "Could not create config directory."}
	}
	_, statErr := os.Stat(sp)
	switch {
	case statErr == nil:
		c.SettingsExisted = true
	case errors.Is(statErr, os.ErrNotExist):
		c.SettingsExisted = false
	default:
		return fallback, modsError{Err: statErr, ReasonText: "Could not stat path."}
	}

	if dirErr := WriteDefaultFile(sp); dirErr != nil {
		return fallback, dirErr
	}
	content, err := os.ReadFile(sp)
	if err != nil {
		return fallback, modsError{Err: err, ReasonText: "Could not read settings file."}
	}
	// Parse env vars first so that the config file takes priority over
	// environment overrides (priority: CLI flags > config file > env > defaults).
	if err := env.ParseWithOptions(&c, env.Options{Prefix: "MODS_"}); err != nil {
		return fallback, modsError{Err: err, ReasonText: "Could not parse environment into settings file."}
	}
	if err := parseSkillsDirsEnv(&c); err != nil {
		return fallback, modsError{Err: err, ReasonText: "Could not parse environment into settings file."}
	}

	if err := yaml.Unmarshal(content, &c); err != nil {
		return fallback, modsError{Err: err, ReasonText: "Could not parse settings file."}
	}
	if err := validateProviderEnums(&c); err != nil {
		return fallback, modsError{Err: err, ReasonText: "Could not validate provider settings."}
	}
	validateReviewMode(&c)

	applySessionDirDefault(&c)
	applySkillsDirsDefault(&c)

	c.applyDefaults()

	return c, nil
}

func validateProviderEnums(c *Config) error {
	for _, api := range c.APIs {
		apiType := stdstrings.ToLower(stdstrings.TrimSpace(api.APIType))
		if apiType != "" && !providerinfo.KnownProtocol(apiType) {
			return fmt.Errorf("provider %s has invalid api-type %q; expected one of %s", api.Name, api.APIType, stdstrings.Join(providerinfo.Protocols(), ", "))
		}
		providerProfile := stdstrings.ToLower(stdstrings.TrimSpace(api.ProviderProfile))
		if providerProfile != "" && !providerinfo.KnownProfile(providerProfile) {
			return fmt.Errorf("provider %s has invalid provider-profile %q; expected one of %s", api.Name, api.ProviderProfile, stdstrings.Join(providerinfo.Profiles(), ", "))
		}
		for modelName, model := range api.Models {
			profile := stdstrings.ToLower(stdstrings.TrimSpace(model.ProviderProfile))
			if profile != "" && !providerinfo.KnownProfile(profile) {
				return fmt.Errorf("provider %s model %s has invalid provider-profile %q; expected one of %s", api.Name, modelName, model.ProviderProfile, stdstrings.Join(providerinfo.Profiles(), ", "))
			}
			switch endpoint := stdstrings.ToLower(stdstrings.TrimSpace(model.Endpoint)); endpoint {
			case "", "responses", "chat-completions", "messages":
			default:
				return fmt.Errorf("provider %s model %s has invalid endpoint %q; expected responses, chat-completions, or messages", api.Name, modelName, model.Endpoint)
			}
		}
	}
	return nil
}

// ApplyDefaults normalizes fields whose zero value (set explicitly via env,
// YAML, or partial CLI input) should fall back to a canonical default. The
// canonical values live in Default() for the no-config case and in the
// tools package for shell-related constants; this method exists so Ensure
// does not have to re-derive each default at a different call site (which
// previously led to drift between Default(), Ensure(), initFlags and the
// tools package).
//
// ApplyDefaults is idempotent: running it twice produces the same Config.
// Callers that construct a Config without going through Ensure (for
// example, tests) should invoke ApplyDefaults to obtain the same
// normalization the production path applies.
func (c *Config) ApplyDefaults() {
	c.applyDefaults()
}

func (c *Config) applyDefaults() {
	if c.WordWrap < 0 {
		c.WordWrap = 0
	}
	if c.MCPTimeout <= 0 {
		c.MCPTimeout = 15 * time.Second
	}
	if c.FormatText == nil {
		c.FormatText = FormatText{
			"markdown": defaultMarkdownFormatText,
			"json":     defaultJSONFormatText,
		}
	}
	if c.Format != "" && c.FormatText[c.Format] == "" {
		c.FormatText[c.Format] = defaultFormatTextFor(c.Format)
	}
	if c.DeepSeekToolsAPIKeyEnv == "" {
		c.DeepSeekToolsAPIKeyEnv = "DEEPSEEK_API_KEY"
	}
	if c.DeepSeekToolsAPIKey == "" {
		c.DeepSeekToolsAPIKey = os.Getenv(c.DeepSeekToolsAPIKeyEnv)
	}
	if c.WebFetchProvider == "" {
		c.WebFetchProvider = "local"
	}
	if c.WebSearchAPIKeyEnv == "" {
		c.WebSearchAPIKeyEnv = DefaultWebSearchAPIKeyEnv
	}
	if c.WebSearchAPIKey == "" {
		c.WebSearchAPIKey = os.Getenv(c.WebSearchAPIKeyEnv)
	}
}

// defaultFormatTextFor returns the canonical FormatText body for the
// given format key. Unknown keys fall back to the markdown body so
// downstream format-text lookups never silently produce empty output.
func defaultFormatTextFor(format string) string {
	switch format {
	case "json":
		return defaultJSONFormatText
	default:
		return defaultMarkdownFormatText
	}
}

func validateReviewMode(c *Config) {
	if validateReviewModeStrict(c.ReviewMode) == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "Warning: invalid review mode %q, defaulting to \"auto\"\n", c.ReviewMode)
	c.ReviewMode = ReviewAuto
}

func validateReviewModeStrict(mode ReviewMode) error {
	switch mode {
	case "", ReviewAuto, ReviewAlways, ReviewNever:
		return nil
	default:
		return fmt.Errorf("invalid review mode %q; expected auto, always, or never", mode)
	}
}

// applySessionDirDefault ensures c.SessionDir always points at the fixed
// session storage directory. The default lives outside Default() because
// the XDG lookup depends on environment variables that are normally only
// resolved at Ensure() time, and we want any partial Ensure() failure to
// still leave callers with a Config they can use for --settings / --config
// flows.
func applySessionDirDefault(c *Config) {
	if c.SessionDir == "" {
		c.SessionDir = defaultSessionDir()
	}
}

// defaultSessionDir resolves the session storage directory. In portable
// mode (mods.yml next to the executable) it lives next to the binary so
// the whole folder is self-contained; otherwise it follows the XDG data
// home. Portable mode intentionally ignores XDG_DATA_HOME.
func defaultSessionDir() string {
	if portableActive() {
		return filepath.Join(executableDir(), "sessions")
	}
	return filepath.Join(xdgDataHome(), "mods", "sessions")
}

// defaultSkillsDirs resolves the default skills directories. Portable mode
// keeps the shared user-level directory and also loads skills next to the
// executable so the portable folder can carry overrides with it.
func defaultSkillsDirs() []string {
	userDir := filepath.Join(xdg.Home, ".agents", "skills")
	if portableActive() {
		return []string{userDir, filepath.Join(executableDir(), "skills")}
	}
	return []string{userDir}
}

// NormalizeSkillsDir expands a leading home-directory marker in a skills
// path. It intentionally leaves relative paths and ~user syntax unchanged.
func NormalizeSkillsDir(path string) string {
	if path == "~" {
		return xdg.Home
	}
	if stdstrings.HasPrefix(path, "~/") ||
		(runtime.GOOS == "windows" && stdstrings.HasPrefix(path, `~\`)) {
		return filepath.Join(xdg.Home, path[2:])
	}
	return path
}

func parseSkillsDirsEnv(c *Config) error {
	value := os.Getenv("MODS_SKILLS_DIRS")
	if value == "" {
		return nil
	}
	c.SkillsDirs = filepath.SplitList(value)
	return nil
}

// applySkillsDirsDefault ensures c.SkillsDirs is a normalized ordered list
// with the default skills directories as its empty/default value.
func applySkillsDirsDefault(c *Config) {
	if len(c.ResolveSkillsDirs()) == 0 {
		c.SkillsDirs = defaultSkillsDirs()
		return
	}
	c.SkillsDirs = c.ResolveSkillsDirs()
}

func (c Config) ResolveSkillsDirs() []string {
	raw := make([]string, 0, len(c.SkillsDirs))
	raw = append(raw, c.SkillsDirs...)

	last := make(map[string]int, len(raw))
	normalized := make([]string, 0, len(raw))
	for _, dir := range raw {
		dir = stdstrings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		dir = NormalizeSkillsDir(dir)
		normalized = append(normalized, dir)
		last[dir] = len(normalized) - 1
	}

	result := normalized[:0]
	for i, dir := range normalized {
		if last[dir] == i {
			result = append(result, dir)
		}
	}
	if len(result) == 0 {
		return defaultSkillsDirs()
	}
	return result
}

func settingsFilePath() (string, error) {
	// Portable mode: a mods.yml next to the executable takes precedence
	// over XDG/home resolution and ignores XDG_CONFIG_HOME.
	if p, ok := portableConfigPath(); ok {
		return p, nil
	}
	return StandardSettingsPath()
}

// StandardSettingsPath returns the XDG/home configuration path without
// considering portable mode. Callers use it when offering an explicit choice
// between standard and portable storage.
func StandardSettingsPath() (string, error) {
	relPath := filepath.Join("mods", "mods.yml")
	configHome, err := xdgConfigHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(configHome, relPath), nil
}

func xdgConfigHome() (string, error) {
	if configHome := os.Getenv("XDG_CONFIG_HOME"); configHome != "" {
		return configHome, nil
	}
	home, err := userHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config"), nil
}

func xdgDataHome() string {
	if dataHome := os.Getenv("XDG_DATA_HOME"); dataHome != "" {
		return dataHome
	}
	home, err := userHomeDir()
	if err == nil {
		return filepath.Join(home, ".local", "share")
	}
	return filepath.Join(xdg.Home, ".local", "share")
}

func userHomeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		return home, nil
	}
	if err != nil {
		return "", err
	}
	return "", errors.New("could not determine user home directory")
}

func WriteDefaultFile(path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return createConfigFile(path)
	} else if err != nil {
		return modsError{Err: err, ReasonText: "Could not stat path."}
	}
	return nil
}

func createConfigFile(path string) error {
	tmpl := template.Must(template.New("config").Parse(configTemplate))

	// Create with restrictive mode in the OpenFile call rather than a
	// post-Create Chmod: the latter leaves a sub-millisecond window during
	// which a 0o666 (& ~umask) file containing the API-key template is
	// readable by other local users. O_EXCL ensures we never silently
	// overwrite an existing file the caller did not consent to clobber.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return modsError{Err: err, ReasonText: "Could not create configuration file."}
	}
	defer func() { _ = f.Close() }()

	m := struct {
		Config Config
		Help   map[string]string
	}{
		Config: Default(),
		Help:   Help,
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, m); err != nil {
		return modsError{Err: err, ReasonText: "Could not render template."}
	}
	if _, err := f.WriteString(textutil.NormalizeLineEndings(buf.String())); err != nil {
		return modsError{Err: err, ReasonText: "Could not write configuration file."}
	}
	return nil
}

func Default() Config {
	return Config{
		PersistentConfig: PersistentConfig{
			FormatText: FormatText{
				"markdown": defaultMarkdownFormatText,
				"json":     defaultJSONFormatText,
			},
			ReviewMode:             ReviewAuto,
			WordWrap:               0,
			MCPTimeout:             15 * time.Second,
			DeepSeekToolsAPIKeyEnv: "DEEPSEEK_API_KEY",
			WebFetchProvider:       "local",
			WebSearch:              false,
			WebSearchProvider:      DefaultWebSearchProvider,
			WebSearchAPIKeyEnv:     DefaultWebSearchAPIKeyEnv,
			BuiltinTools: BuiltinToolsConfig{
				Filesystem:   FilesystemAuto,
				Shell:        true,
				ShellTimeout: tools.DefaultShellTimeout,
			},
		},
	}
}
