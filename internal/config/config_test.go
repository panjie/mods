package config

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unicode"

	"github.com/adrg/xdg"
	"github.com/caarlos0/env/v9"
	"github.com/panjie/mods/internal/pathutil"
	"github.com/panjie/mods/internal/prompts"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestRetiredCommandSettingsAreIgnored(t *testing.T) {
	legacy := "review-mode: auto\ncommand-simplification: once\nbuiltin-tools:\n  shell-read-only-commands: ['custom-tool']\n  shell: true\n"
	cfg := Default()
	require.NoError(t, yaml.Unmarshal([]byte(legacy), &cfg))
	require.Equal(t, ReviewAuto, cfg.ReviewMode)
	require.True(t, cfg.BuiltinTools.Shell)
	encoded, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "command-simplification")
	require.NotContains(t, string(encoded), "shell-read-only-commands")
	path := writeTestConfig(t, legacy)
	require.NoError(t, MergeSettingsYAML(path, []byte("review-mode: always\n")))
	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(contents), "command-simplification: once", "unrelated legacy settings must not be rewritten")
}

func TestConfig(t *testing.T) {
	t.Run("old format text", func(t *testing.T) {
		var cfg Config
		require.NoError(t, yaml.Unmarshal([]byte("format-text: as markdown"), &cfg))
		require.Equal(t, FormatText(map[string]string{
			"markdown": "as markdown",
		}), cfg.FormatText)
	})
	t.Run("new format text", func(t *testing.T) {
		var cfg Config
		require.NoError(t, yaml.Unmarshal([]byte("format-text:\n  markdown: as markdown\n  json: as json"), &cfg))
		require.Equal(t, FormatText(map[string]string{
			"markdown": "as markdown",
			"json":     "as json",
		}), cfg.FormatText)
	})
}

func TestSelfHelpSettingsCoverEveryPersistentConfigKey(t *testing.T) {
	documented := make(map[string]SettingInfo)
	for _, setting := range SelfHelpSettings() {
		require.NotEmpty(t, setting.Description, setting.Path)
		require.NotContains(t, documented, setting.Path, "duplicate setting path")
		documented[setting.Path] = setting
	}
	configType := reflect.TypeFor[PersistentConfig]()
	for i := range configType.NumField() {
		field := configType.Field(i)
		if field.Name == "System" {
			continue // Deprecated compatibility-only key.
		}
		key := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if key == "" {
			key = strings.ToLower(field.Name)
		}
		require.Contains(t, documented, key,
			"self-help settings must include persistent config key %q", key)
	}
}

func TestSelfHelpSettingsIncludeNestedSchemasAndSafeDefaults(t *testing.T) {
	documented := make(map[string]SettingInfo)
	for _, setting := range SelfHelpSettings() {
		documented[setting.Path] = setting
	}
	for _, path := range []string{
		"prompts.identity",
		"prompts.workflow",
		"prompts.tool-selection",
		"builtin-tools.filesystem",
		"builtin-tools.shell-timeout",
		"mcp-servers.<server>.pass-env-all",
		"apis.<provider>.api-type",
		"apis.<provider>.api-key-env",
		"apis.<provider>.models.<model>.reasoning-effort",
		"apis.<provider>.models.<model>.reasoning-effort-off",
		"apis.<provider>.models.<model>.extra-params",
		"apis.<provider>.models.<model>.endpoint",
	} {
		require.Contains(t, documented, path)
		require.NotEmpty(t, documented[path].Description, path)
	}
	require.Equal(t, "0", documented["word-wrap"].Default)
	require.Equal(t, "auto", documented["review-mode"].Default)
	require.Equal(t, "false", documented["web-search"].Default)
	require.Equal(t, DefaultWebSearchProvider, documented["web-search-provider"].Default)
	require.Equal(t, DefaultWebSearchAPIKeyEnv, documented["web-search-api-key-env"].Default)
	require.Equal(t, "1m0s", documented["builtin-tools.shell-timeout"].Default)
	for _, path := range []string{
		"web-search-api-key",
		"prompts.identity",
		"prompts.workflow",
		"apis.<provider>.api-key",
		"apis.<provider>.api-key-cmd",
		"apis.<provider>.models.<model>.extra-params",
		"apis.<provider>.models.<model>.endpoint",
	} {
		require.Empty(t, documented[path].Default, path)
	}
}

func TestPromptConfig(t *testing.T) {
	var cfg Config
	require.NoError(t, yaml.Unmarshal([]byte(`prompts:
  identity: custom identity
  workflow: custom workflow
  tool-selection: custom tools
`), &cfg))

	require.Equal(t, "custom identity", cfg.Prompts.Identity)
	require.Equal(t, "custom workflow", cfg.Prompts.Workflow)
	require.Equal(t, "custom tools", cfg.Prompts.ToolSelection)
	require.Equal(t, "custom identity", cfg.Prompts.Value(prompts.KeyIdentity))
	require.Equal(t, "custom workflow", cfg.Prompts.Value(prompts.KeyWorkflow))
}

func TestReasoningEffortOffYAML(t *testing.T) {
	var cfg Config
	require.NoError(t, yaml.Unmarshal([]byte(`apis:
  azure:
    models:
      deployment-name:
        reasoning-effort: high
        reasoning-effort-off: none
`), &cfg))

	require.Len(t, cfg.APIs, 1)
	model := cfg.APIs[0].Models["deployment-name"]
	require.Equal(t, "high", model.ReasoningEffort)
	require.Equal(t, "none", model.ReasoningEffortOff)
}

func TestValidateReviewMode(t *testing.T) {
	cfg := &Config{}
	cfg.ReviewMode = ""
	validateReviewMode(cfg)
	require.Equal(t, ReviewMode(""), cfg.ReviewMode) // empty is valid, left alone

	cfg = &Config{}
	cfg.ReviewMode = ReviewAuto
	validateReviewMode(cfg)
	require.Equal(t, ReviewAuto, cfg.ReviewMode)

	cfg = &Config{}
	cfg.ReviewMode = ReviewAlways
	validateReviewMode(cfg)
	require.Equal(t, ReviewAlways, cfg.ReviewMode)

	cfg = &Config{}
	cfg.ReviewMode = ReviewNever
	validateReviewMode(cfg)
	require.Equal(t, ReviewNever, cfg.ReviewMode)

	cfg = &Config{}
	cfg.ReviewMode = "mutable"
	validateReviewMode(cfg)
	require.Equal(t, ReviewAuto, cfg.ReviewMode) // invalid resets to default
}

func TestDefaultPromptText(t *testing.T) {
	cfg := Default()

	require.Contains(t, MinimalSystemPrompt, "Unless the user explicitly requests otherwise")
	require.Contains(t, MinimalSystemPrompt, "output only the final answer")

	require.Equal(t,
		"Format the response as Markdown. Do not wrap the whole response in a code fence unless the user explicitly requests it.",
		cfg.FormatText["markdown"],
	)
	require.Equal(t,
		prompts.JSONFormat,
		cfg.FormatText["json"],
	)
}

func TestToolSelectionRulesCoverCoreChoices(t *testing.T) {
	require.Contains(t, ToolSelectionRules, "Prefer fs_* tools")
	require.Contains(t, ToolSelectionRules, "Prefer process_run for one executable")
	require.Contains(t, ToolSelectionRules, "Use shell_run for pipelines")
	require.Contains(t, ToolSelectionRules, "reported PowerShell host")
	require.Contains(t, ToolSelectionRules, "correct once or twice using errors")
	// Tool mechanics belong to the tool descriptions, not this prompt.
	require.NotContains(t, ToolSelectionRules, "Get-ChildItem")
	require.NotContains(t, ToolSelectionRules, "Script execution still follows")
}

func TestWorkingDirectoryIsNotPersistentSetting(t *testing.T) {
	require.NotContains(t, Help, "workspace")
	require.NotContains(t, Help, "builtin-tools.workspace")

	cwd, err := os.Getwd()
	require.NoError(t, err)
	canonical, err := pathutil.EvalSymlinks(cwd)
	require.NoError(t, err)
	cfg := Default()
	// Old configuration cannot redirect tools or project-instruction loading.
	require.NoError(t, yaml.Unmarshal([]byte("builtin-tools:\n  workspace: /obsolete\n"), &cfg))
	require.Equal(t, canonical, cfg.ResolveWorkingDir().Canonical)
	require.Equal(t, cwd, cfg.ResolveWorkingDir().Display)

	cfg.WorkingDir = t.TempDir()
	encoded, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "workspace:")
	require.NotContains(t, string(encoded), cfg.WorkingDir)
}

func TestDefaultToolSettings(t *testing.T) {
	cfg := Default()

	require.Equal(t, FilesystemAuto, cfg.BuiltinTools.Filesystem)
	require.True(t, cfg.BuiltinTools.Shell)
	require.False(t, cfg.WebSearch)
	require.Equal(t, DefaultWebSearchProvider, cfg.WebSearchProvider)
}

func TestWebSearchDefaultsPreserveExplicitCustomProvider(t *testing.T) {
	t.Run("missing fields use defaults", func(t *testing.T) {
		cfg := Default()
		require.NoError(t, yaml.Unmarshal([]byte("word-wrap: 100\n"), &cfg))
		require.False(t, cfg.WebSearch)
		require.Equal(t, DefaultWebSearchProvider, cfg.WebSearchProvider)
	})

	t.Run("explicit custom provider remains enabled", func(t *testing.T) {
		cfg := Default()
		require.NoError(t, yaml.Unmarshal([]byte("web-search: true\nweb-search-provider: https://search.example.com\n"), &cfg))
		require.True(t, cfg.WebSearch)
		require.Equal(t, "https://search.example.com", cfg.WebSearchProvider)
	})
}

func TestDeepSeekWebSearchConfig(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "deepseek-env-key")
	t.Setenv("TAVILY_API_KEY", "tavily-env-key")
	for _, key := range []string{"", "explicit-search-key"} {
		t.Run("key="+key, func(t *testing.T) {
			cfg := Default()
			require.NoError(t, yaml.Unmarshal([]byte("web-search: true\nweb-search-provider: deepseek\nweb-search-api-key-env: DEEPSEEK_API_KEY\n"), &cfg))
			cfg.WebSearchAPIKey = key
			cfg.ApplyDefaults()
			require.True(t, cfg.WebSearch)
			require.Equal(t, "deepseek", cfg.WebSearchProvider)
			if key == "" {
				require.Equal(t, "deepseek-env-key", cfg.WebSearchAPIKey)
			} else {
				require.Equal(t, key, cfg.WebSearchAPIKey)
			}
		})
	}
}

func TestMinimalConfig(t *testing.T) {
	t.Run("yaml", func(t *testing.T) {
		var cfg Config
		require.NoError(t, yaml.Unmarshal([]byte("minimal: true"), &cfg))
		require.True(t, cfg.Minimal)
	})

	t.Run("env", func(t *testing.T) {
		t.Setenv("MODS_MINIMAL", "true")
		var cfg Config
		require.NoError(t, env.ParseWithOptions(&cfg, env.Options{Prefix: "MODS_"}))
		require.True(t, cfg.Minimal)
	})
}

func TestSessionSaveConfig(t *testing.T) {
	t.Run("default is false", func(t *testing.T) {
		require.False(t, Default().NoSave)
	})

	t.Run("no-save is not settable via env or yaml", func(t *testing.T) {
		t.Setenv("MODS_NO_SAVE", "true")
		var cfg Config
		require.NoError(t, env.ParseWithOptions(&cfg, env.Options{Prefix: "MODS_"}))
		require.False(t, cfg.NoSave)

		require.NoError(t, yaml.Unmarshal([]byte("no-save: true"), &cfg))
		require.False(t, cfg.NoSave)
	})
}

func TestImageInputsAreCLIOnly(t *testing.T) {
	t.Run("yaml", func(t *testing.T) {
		var cfg Config
		require.NoError(t, yaml.Unmarshal([]byte(`
images:
  - screenshot.png
stdin-image: true
clipboard-image: true
`), &cfg))
		require.Empty(t, cfg.Images)
		require.False(t, cfg.StdinImage)
		require.False(t, cfg.ClipboardImage)
	})

	t.Run("env", func(t *testing.T) {
		t.Setenv("MODS_IMAGES", "screenshot.png")
		t.Setenv("MODS_STDIN_IMAGE", "true")
		t.Setenv("MODS_CLIPBOARD_IMAGE", "true")
		var cfg Config
		require.NoError(t, env.ParseWithOptions(&cfg, env.Options{Prefix: "MODS_"}))
		require.Empty(t, cfg.Images)
		require.False(t, cfg.StdinImage)
		require.False(t, cfg.ClipboardImage)
	})
}

func TestHideToolStatusConfig(t *testing.T) {
	t.Run("yaml", func(t *testing.T) {
		var cfg Config
		require.NoError(t, yaml.Unmarshal([]byte("hide-tool-status: true"), &cfg))
		require.True(t, cfg.HideToolStatus)
	})

	t.Run("env", func(t *testing.T) {
		t.Setenv("MODS_HIDE_TOOL_STATUS", "true")
		var cfg Config
		require.NoError(t, env.ParseWithOptions(&cfg, env.Options{Prefix: "MODS_"}))
		require.True(t, cfg.HideToolStatus)
	})
}

func TestConfigTemplateCoversEveryPersistentSetting(t *testing.T) {
	rendered := readDefaultConfigFile(t)

	for _, setting := range SelfHelpSettings() {
		if strings.Contains(setting.Path, "<") {
			// Map placeholders (apis.<provider>, mcp-servers.<server>) have no
			// single template key; their value schemas are covered by
			// TestSelfHelpSettingsIncludeNestedSchemasAndSafeDefaults.
			continue
		}
		leaf := setting.Path[strings.LastIndex(setting.Path, ".")+1:]
		require.Truef(t, configTemplateDeclaresKey(rendered, leaf),
			"setting %q is missing from config_template.yml", setting.Path)
	}
}

// TestConfigTemplateUsesOnlyDocumentedHelpKeys guards the template's help
// interpolation. {{ index .Help "x" }} renders an empty line rather than failing
// when x is absent from the Help map, so a typo would silently drop the
// documentation for that key instead of breaking anything.
func TestConfigTemplateUsesOnlyDocumentedHelpKeys(t *testing.T) {
	pattern := regexp.MustCompile(`\{\{\s*index \.Help "([^"]+)"\s*\}\}`)
	keys := pattern.FindAllStringSubmatch(configTemplate, -1)
	require.NotEmpty(t, keys, "the template must interpolate configuration help text")
	for _, match := range keys {
		require.Contains(t, Help, match[1], "config_template.yml interpolates an unknown Help key")
	}
}

// TestConfigTemplateRendersHelpTextForEveryKey asserts the interpolation
// actually reaches the generated file, so a key whose help was dropped from the
// template (rather than typo'd) is caught too.
func TestConfigTemplateRendersHelpTextForEveryKey(t *testing.T) {
	rendered := readDefaultConfigFile(t)
	pattern := regexp.MustCompile(`\{\{\s*index \.Help "([^"]+)"\s*\}\}`)
	for _, match := range pattern.FindAllStringSubmatch(configTemplate, -1) {
		help := Help[match[1]]
		if help == "" {
			continue
		}
		require.Containsf(t, rendered, help,
			"the generated config file does not contain the help text for %q", match[1])
	}
}

// readDefaultConfigFile renders the default config file the user would get.
func readDefaultConfigFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, createConfigFile(path))
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(content)
}

// configTemplateDeclaresKey reports whether the rendered template declares key as
// a YAML key, at any nesting depth, commented out or not.
func configTemplateDeclaresKey(rendered, key string) bool {
	for _, line := range strings.Split(rendered, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if strings.HasPrefix(line, key+":") {
			return true
		}
	}
	return false
}

func TestShowTokenUsageConfig(t *testing.T) {
	require.False(t, Default().ShowTokenUsage)

	var yamlCfg Config
	require.NoError(t, yaml.Unmarshal([]byte("show-token-usage: true"), &yamlCfg))
	require.True(t, yamlCfg.ShowTokenUsage)

	t.Setenv("MODS_SHOW_TOKEN_USAGE", "true")
	var envCfg Config
	require.NoError(t, env.ParseWithOptions(&envCfg, env.Options{Prefix: "MODS_"}))
	require.True(t, envCfg.ShowTokenUsage)
}

func TestNerdFontGlyphsConfig(t *testing.T) {
	require.False(t, Default().NerdFontGlyphs)

	var yamlCfg Config
	require.NoError(t, yaml.Unmarshal([]byte("nerd-font-glyphs: true"), &yamlCfg))
	require.True(t, yamlCfg.NerdFontGlyphs)

	t.Setenv("MODS_NERD_FONT_GLYPHS", "true")
	var envCfg Config
	require.NoError(t, env.ParseWithOptions(&envCfg, env.Options{Prefix: "MODS_"}))
	require.True(t, envCfg.NerdFontGlyphs)
}

func TestConfigTemplateOmitsCLIOnlyImageInputs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, createConfigFile(path))
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	text := string(content)
	require.NotContains(t, text, "\n# Images\n")
	require.NotContains(t, text, "\n# images:")
	require.NotContains(t, text, "\n# stdin-image:")
	require.NotContains(t, text, "\n# clipboard-image:")
}

func TestCreateConfigFileUsesLFLineEndings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, createConfigFile(path))

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(content), "\r")
}

func TestConfigTemplateUsesEnglishNeutralSections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, createConfigFile(path))

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	for _, r := range string(content) {
		require.Falsef(t, unicode.Is(unicode.Han, r), "config template must not contain Chinese characters: %q", r)
	}
}

func TestConfigTemplateOmitsDefaultProviderModelLists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, createConfigFile(path))

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg Config
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	require.Empty(t, cfg.Model)

	builtinProviders := map[string]struct{}{
		"openai":     {},
		"google":     {},
		"anthropic":  {},
		"azure":      {},
		"deepseek":   {},
		"glm":        {},
		"minimax":    {},
		"qwen":       {},
		"kimi":       {},
		"openrouter": {},
		"ollama":     {},
	}
	for _, api := range cfg.APIs {
		if _, ok := builtinProviders[api.Name]; ok {
			require.Emptyf(t, api.Models, "default provider %s should not ship model lists", api.Name)
		}
	}
}

func TestAPITypeYAML(t *testing.T) {
	t.Run("decodes api-type on a custom provider", func(t *testing.T) {
		var cfg Config
		require.NoError(t, yaml.Unmarshal([]byte(`apis:
  acme-claude:
    api-type: anthropic
    base-url: https://acme.example.com/v1
    api-key-env: ACME_API_KEY
    models:
      claude-sonnet-4:
        aliases: ["acme-sonnet"]
`), &cfg))
		require.Len(t, cfg.APIs, 1)
		require.Equal(t, "acme-claude", cfg.APIs[0].Name)
		require.Equal(t, "anthropic", cfg.APIs[0].APIType)
		require.Equal(t, "https://acme.example.com/v1", cfg.APIs[0].BaseURL)
	})

	t.Run("api-type defaults to empty", func(t *testing.T) {
		var cfg Config
		require.NoError(t, yaml.Unmarshal([]byte(`apis:
  custom:
    base-url: https://example.com/v1
    models:
      m: {}
`), &cfg))
		require.Empty(t, cfg.APIs[0].APIType)
	})
}

func TestProviderProfileYAML(t *testing.T) {
	var cfg Config
	require.NoError(t, yaml.Unmarshal([]byte(`
apis:
  router:
    api-type: openai
    provider-profile: openai
    models:
      deepseek-v4-flash:
        provider-profile: deepseek
        endpoint: responses
`), &cfg))
	require.Equal(t, "openai", cfg.APIs[0].ProviderProfile)
	require.Equal(t, "deepseek", cfg.APIs[0].Models["deepseek-v4-flash"].ProviderProfile)
}

func TestValidateProviderEnums(t *testing.T) {
	t.Run("normalizes case and whitespace", func(t *testing.T) {
		cfg := Config{PersistentConfig: PersistentConfig{APIs: APIs{{
			Name: "router", APIType: " OpenAI ", ProviderProfile: " DeepSeek ",
			Models: map[string]Model{"m": {Endpoint: " Responses ", ProviderProfile: " Qwen "}},
		}}}}
		require.NoError(t, validateProviderEnums(&cfg))
	})
	t.Run("rejects typo", func(t *testing.T) {
		cfg := Config{PersistentConfig: PersistentConfig{APIs: APIs{{Name: "router", APIType: "anthrpic"}}}}
		require.ErrorContains(t, validateProviderEnums(&cfg), "invalid api-type")
	})
}

func TestConfigTemplateDocumentsAPIType(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, createConfigFile(path))

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(content), "api-type: anthropic")
}

func TestConfigTemplateDocumentsReasoningEffortOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, createConfigFile(path))

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(content), "reasoning-effort-off: none")
}

func TestFilesystemModeYAML(t *testing.T) {
	t.Run("string auto", func(t *testing.T) {
		var cfg Config
		require.NoError(t, yaml.Unmarshal([]byte("builtin-tools:\n  filesystem: auto"), &cfg))
		require.Equal(t, FilesystemAuto, cfg.BuiltinTools.Filesystem)
	})

	t.Run("legacy bool true", func(t *testing.T) {
		var cfg Config
		require.NoError(t, yaml.Unmarshal([]byte("builtin-tools:\n  filesystem: true"), &cfg))
		require.Equal(t, FilesystemAlways, cfg.BuiltinTools.Filesystem)
	})

	t.Run("legacy bool false", func(t *testing.T) {
		var cfg Config
		require.NoError(t, yaml.Unmarshal([]byte("builtin-tools:\n  filesystem: false"), &cfg))
		require.Equal(t, FilesystemNever, cfg.BuiltinTools.Filesystem)
	})
}

func TestSettingsFilePathUsesUniversalXDG(t *testing.T) {
	defer swapExecutableDir("")()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")

	path, err := settingsFilePath()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(home, ".config", "mods", "mods.yml"), path)

	xdgConfigHome := filepath.Join(t.TempDir(), "xdg-config")
	t.Setenv("XDG_CONFIG_HOME", xdgConfigHome)

	path, err = settingsFilePath()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(xdgConfigHome, "mods", "mods.yml"), path)
}

func TestEnsureReportsSettingsExistedFalseWhenCreatingDefault(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)

	cfg, err := Ensure()

	require.NoError(t, err)
	require.False(t, cfg.SettingsExisted)
	require.FileExists(t, cfg.SettingsPath)
}

func TestEnsureReportsSettingsExistedTrueWhenFileAlreadyExists(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)

	first, err := Ensure()
	require.NoError(t, err)
	require.False(t, first.SettingsExisted)

	second, err := Ensure()

	require.NoError(t, err)
	require.True(t, second.SettingsExisted)
	require.Equal(t, first.SettingsPath, second.SettingsPath)
}

func TestEnsureResetsInvalidReviewMode(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	path := filepath.Join(configHome, "mods", "mods.yml")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("review-mode: mutable\n"), 0o600))

	cfg, err := Ensure()

	require.NoError(t, err)
	require.Equal(t, ReviewAuto, cfg.ReviewMode)
}

// TestEnsureReturnsCompleteConfigOnError pins the invariant that every
// error path from Ensure() returns a Config the caller can still use:
// SettingsPath is filled in as soon as it is known, SessionDir always has
// the default value, and the rest matches Default(). Callers of
// --settings / --config keep the returned value after a partial failure,
// so a half-initialised Config would surface as zero-valued fields
// downstream.
func TestEnsureReturnsCompleteConfigOnError(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	// Write a syntactically invalid YAML so the yaml.Unmarshal branch in
	// Ensure() takes its error return, exercising one of the middle
	// failure paths.
	path := filepath.Join(configHome, "mods", "mods.yml")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("not: [a: valid: yaml"), 0o600))

	cfg, err := Ensure()
	require.Error(t, err, "Ensure must surface the parse error")

	// Even on failure, callers must observe a usable Config.
	require.NotEmpty(t, cfg.SettingsPath,
		"SettingsPath must be set so --settings / --config can locate the file")
	require.NotEmpty(t, cfg.SessionDir,
		"SessionDir must have its default so the session layer never sees an empty path")
	require.Equal(t, Default().ReviewMode, cfg.ReviewMode,
		"non-failure fields must keep their Default() value")
	require.Equal(t, Default().WordWrap, cfg.WordWrap)
	require.Equal(t, Default().Format, cfg.Format)
	require.Equal(t, Default().MCPTimeout, cfg.MCPTimeout)
}
func TestCreateConfigFileRefusesToOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, createConfigFile(path))

	err := createConfigFile(path)
	require.Error(t, err, "createConfigFile must not silently overwrite an existing file")
}

// TestCreateConfigFilePermissionsOnUnix asserts the file is created with
// 0o600 in a single syscall, eliminating the post-create chmod race
// window that previously exposed the API-key template to other users.
// Permission bits on Windows do not follow POSIX conventions, so the test
// is unix-only.
func TestCreateConfigFilePermissionsOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits do not follow POSIX conventions on Windows")
	}
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, createConfigFile(path))

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestResolveSkillsDirsDefault(t *testing.T) {
	cfg := Config{}
	applySkillsDirsDefault(&cfg)
	require.Equal(t, []string{filepath.Join(xdg.Home, ".agents", "skills")}, cfg.ResolveSkillsDirs())
}

func TestResolveSkillsDirsDefaultWithoutApplyingDefaults(t *testing.T) {
	cfg := Config{}
	require.Equal(t, []string{filepath.Join(xdg.Home, ".agents", "skills")}, cfg.ResolveSkillsDirs())
}

func TestResolveSkillsDirsYAMLOverride(t *testing.T) {
	var cfg Config
	require.NoError(t, yaml.Unmarshal([]byte("skills-dirs:\n  - ~/team-skills\n  - ./project-skills\n"), &cfg))
	applySkillsDirsDefault(&cfg)
	require.Equal(t, []string{
		filepath.Join(xdg.Home, "team-skills"),
		"./project-skills",
	}, cfg.ResolveSkillsDirs())
}

func TestResolveSkillsDirsEnvPathList(t *testing.T) {
	t.Setenv("MODS_SKILLS_DIRS", filepath.Join("env", "one")+string(os.PathListSeparator)+filepath.Join("env", "two"))
	cfg := Default()
	require.NoError(t, parseSkillsDirsEnv(&cfg))
	applySkillsDirsDefault(&cfg)
	require.Equal(t, []string{filepath.Join("env", "one"), filepath.Join("env", "two")}, cfg.ResolveSkillsDirs())
}

func TestResolveSkillsDirsIgnoresEmptyAndKeepsLastDuplicate(t *testing.T) {
	cfg := Config{PersistentConfig: PersistentConfig{
		SkillsDirs: []string{"/skills/global", "", "/skills/project", "/skills/global"},
	}}
	applySkillsDirsDefault(&cfg)
	require.Equal(t, []string{"/skills/project", "/skills/global"}, cfg.ResolveSkillsDirs())
}

func TestNormalizeSkillsDirExpandsHome(t *testing.T) {
	require.Equal(t, xdg.Home, NormalizeSkillsDir("~"))
	require.Equal(t, filepath.Join(xdg.Home, ".agents", "skills"), NormalizeSkillsDir("~/.agents/skills"))
}

func TestNormalizeSkillsDirLeavesRelativePathUnchanged(t *testing.T) {
	require.Equal(t, filepath.Join("relative", "skills"), NormalizeSkillsDir(filepath.Join("relative", "skills")))
}

func TestRemovedShellClassifierSettingsAreIgnored(t *testing.T) {
	var cfg Config
	require.NoError(t, yaml.Unmarshal([]byte(`shell-classify-prompt: legacy prompt
prompts:
  shell-classifier: legacy classifier
  workflow: retained workflow
`), &cfg))
	require.Equal(t, "retained workflow", cfg.Prompts.Workflow)
	encoded, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "shell-classifier")
	require.NotContains(t, string(encoded), "shell-classify-prompt")
}

func TestHideChatPathConfig(t *testing.T) {
	var cfg Config
	require.NoError(t, yaml.Unmarshal([]byte("hide-chat-path: true"), &cfg))
	require.True(t, cfg.HideChatPath)
	cfg = Config{}
	t.Setenv("MODS_HIDE_CHAT_PATH", "true")
	require.NoError(t, env.ParseWithOptions(&cfg, env.Options{Prefix: "MODS_"}))
	require.True(t, cfg.HideChatPath)
}

func TestWordWrapDefaultsAndExplicitValues(t *testing.T) {
	require.Zero(t, Default().WordWrap)
	for _, width := range []int{0, 40, 100} {
		cfg := Default()
		cfg.WordWrap = width
		cfg.ApplyDefaults()
		require.Equal(t, width, cfg.WordWrap)
	}
}

func TestDeepSeekToolsConfig(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "env-key")
	cfg := Default()
	require.False(t, cfg.DeepSeekTools)
	require.Equal(t, "local", cfg.WebFetchProvider)
	require.NoError(t, yaml.Unmarshal([]byte("deepseek-tools: true\nweb-fetch-provider: deepseek\n"), &cfg))
	cfg.ApplyDefaults()
	require.True(t, cfg.DeepSeekTools)
	require.Equal(t, "env-key", cfg.DeepSeekToolsAPIKey)
	require.Equal(t, "deepseek", cfg.WebFetchProvider)
	require.NoError(t, yaml.Unmarshal([]byte("deepseek-tools-api-key: explicit-key\n"), &cfg))
	cfg.ApplyDefaults()
	require.Equal(t, "explicit-key", cfg.DeepSeekToolsAPIKey)
	for _, s := range SelfHelpSettings() {
		if s.Path == "deepseek-tools-api-key" {
			require.NotContains(t, s.Default, "key")
		}
	}
}
