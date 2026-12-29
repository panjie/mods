package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// writeTestConfig writes the given YAML to a temp file and returns its path.
func writeTestConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "mods.yml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// loadAsMap reads the YAML file back into a generic map for assertions.
func loadAsMap(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, yaml.Unmarshal(data, &m))
	return m
}

func TestSaveFieldPaths_TopLevel(t *testing.T) {
	path := writeTestConfig(t, `# my config
default-api: openai
default-model: gpt-5.4
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"default-api"}, Value: "deepseek"},
		{Path: []string{"default-model"}, Value: "deepseek-v4-flash"},
	}))

	m := loadAsMap(t, path)
	require.Equal(t, "deepseek", m["default-api"])
	require.Equal(t, "deepseek-v4-flash", m["default-model"])
}

func TestSaveFieldPaths_PreservesComments(t *testing.T) {
	path := writeTestConfig(t, `# top comment
default-api: openai  # inline comment
# section comment
default-model: gpt-5.4
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"default-api"}, Value: "anthropic"},
	}))

	// Comments must survive the round-trip.
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	s := string(data)
	require.Contains(t, s, "# top comment")
	require.Contains(t, s, "# inline comment")
	require.Contains(t, s, "# section comment")
}

func TestSaveFieldPaths_NestedMapping(t *testing.T) {
	path := writeTestConfig(t, `builtin-tools:
  filesystem: auto
  shell: false
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"builtin-tools", "filesystem"}, Value: "true"},
		{Path: []string{"builtin-tools", "shell"}, Value: true},
	}))

	m := loadAsMap(t, path)
	bt := m["builtin-tools"].(map[string]any)
	require.Equal(t, "true", bt["filesystem"])
	require.Equal(t, true, bt["shell"])
}

func TestSaveFieldPaths_DeeplyNested(t *testing.T) {
	path := writeTestConfig(t, `apis:
  openai:
    base-url: https://api.openai.com/v1
    api-key-env: OPENAI_API_KEY
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"apis", "openai", "api-key-env"}, Value: "MY_CUSTOM_KEY"},
		{Path: []string{"apis", "openai", "api-key"}, Value: "sk-test-123"},
	}))

	m := loadAsMap(t, path)
	apis := m["apis"].(map[string]any)
	openai := apis["openai"].(map[string]any)
	require.Equal(t, "MY_CUSTOM_KEY", openai["api-key-env"])
	require.Equal(t, "sk-test-123", openai["api-key"])
	// Untouched field must survive.
	require.Equal(t, "https://api.openai.com/v1", openai["base-url"])
}

func TestSaveFieldPaths_CreatesMissingPath(t *testing.T) {
	path := writeTestConfig(t, `default-api: openai
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"builtin-tools", "filesystem"}, Value: "auto"},
		{Path: []string{"builtin-tools", "shell"}, Value: false},
	}))

	m := loadAsMap(t, path)
	bt := m["builtin-tools"].(map[string]any)
	require.Equal(t, "auto", bt["filesystem"])
	require.Equal(t, false, bt["shell"])
}

func TestSaveFieldPaths_CreatesMissingDeepPath(t *testing.T) {
	path := writeTestConfig(t, `default-api: openai
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"apis", "groq", "base-url"}, Value: "https://api.groq.com/openai/v1"},
		{Path: []string{"apis", "groq", "api-key-env"}, Value: "GROQ_API_KEY"},
	}))

	m := loadAsMap(t, path)
	apis := m["apis"].(map[string]any)
	groq := apis["groq"].(map[string]any)
	require.Equal(t, "https://api.groq.com/openai/v1", groq["base-url"])
	require.Equal(t, "GROQ_API_KEY", groq["api-key-env"])
}

func TestSaveFieldPathsWritesTwoSpaceIndent(t *testing.T) {
	path := writeTestConfig(t, `apis:
  openai:
    models:
      existing: {}
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"apis", "openai", "models", "gpt-5", "thinking-budget"}, Value: 2048},
	}))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)
	require.Contains(t, content, "  openai:\n    models:\n      existing: {}\n      gpt-5:\n        thinking-budget: 2048")
	require.NotContains(t, content, "    openai:")
}

func TestSaveFieldPaths_ModelNameWithSeparators(t *testing.T) {
	path := writeTestConfig(t, `apis:
  openrouter:
    models: {}
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{
			Path:  []string{"apis", "openrouter", "models", "vendor/gpt-5.5:latest", "thinking-budget"},
			Value: 8192,
		},
	}))

	m := loadAsMap(t, path)
	apis := m["apis"].(map[string]any)
	openrouter := apis["openrouter"].(map[string]any)
	models := openrouter["models"].(map[string]any)
	model := models["vendor/gpt-5.5:latest"].(map[string]any)
	require.Equal(t, 8192, model["thinking-budget"])
	require.NotContains(t, models, "vendor/gpt-5")
}

func TestSaveFieldPaths_BoolSerialization(t *testing.T) {
	path := writeTestConfig(t, `builtin-tools:
  shell: false
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"builtin-tools", "shell"}, Value: true},
	}))

	// The YAML should contain an unquoted bool, not a string.
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(data), "shell: true")
	require.NotContains(t, string(data), `"true"`)
}

func TestSaveFieldPaths_EmptyMapCreatesEmptyMapping(t *testing.T) {
	path := writeTestConfig(t, `default-api: openai
apis: {}
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"apis", "groq", "models", "llama-3.3-70b-versatile"}, Value: map[string]any{}},
	}))

	// Round-trip: the model entry exists as an empty mapping.
	m := loadAsMap(t, path)
	apis := m["apis"].(map[string]any)
	groq := apis["groq"].(map[string]any)
	models := groq["models"].(map[string]any)
	model := models["llama-3.3-70b-versatile"].(map[string]any)
	require.Empty(t, model)

	// On disk the model renders as `name: {}` so the file stays readable
	// and the entry is unmistakably empty rather than missing.
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(data), "llama-3.3-70b-versatile: {}")
}

func TestSaveFieldPaths_NonEmptyMapWritesMapping(t *testing.T) {
	path := writeTestConfig(t, `default-api: openai
apis: {}
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"apis", "groq", "models", "llama-3.3-70b-versatile"}, Value: map[string]any{
			"thinking-budget": 2048,
			"fallback":        "llama-3.1-8b-instant",
		}},
	}))

	m := loadAsMap(t, path)
	apis := m["apis"].(map[string]any)
	groq := apis["groq"].(map[string]any)
	models := groq["models"].(map[string]any)
	model := models["llama-3.3-70b-versatile"].(map[string]any)
	require.Equal(t, 2048, model["thinking-budget"])
	require.Equal(t, "llama-3.1-8b-instant", model["fallback"])
}

func TestSaveFieldPaths_DeleteField(t *testing.T) {
	path := writeTestConfig(t, `web-search: true
web-search-provider: tavily
web-search-api-key: tvly-test
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{Path: []string{"web-search-api-key"}, Value: nil},
	}))

	m := loadAsMap(t, path)
	require.Equal(t, true, m["web-search"])
	require.Equal(t, "tavily", m["web-search-provider"])
	require.NotContains(t, m, "web-search-api-key")
}

func TestMergeSettingsYAMLRecursivelyMergesMappings(t *testing.T) {
	path := writeTestConfig(t, `# user config
default-api: openai
apis:
  acme-google:
    base-url: https://old.example.com  # keep this comment
    api-key-env: ACME_GOOGLE_API_KEY
    models:
      existing-model: {}
skills-dirs:
  - ./existing-skills
`)

	patch := []byte(`default-api: acme-google
apis:
  acme-google:
    api-type: google
    base-url: https://gateway.example.com
    api-key: sk-abcde
    models:
      gemini-3.0-pro: {}
`)
	require.NoError(t, MergeSettingsYAML(path, patch))

	m := loadAsMap(t, path)
	require.Equal(t, "acme-google", m["default-api"])
	apis := m["apis"].(map[string]any)
	provider := apis["acme-google"].(map[string]any)
	require.Equal(t, "google", provider["api-type"])
	require.Equal(t, "https://gateway.example.com", provider["base-url"])
	require.Equal(t, "sk-abcde", provider["api-key"])
	require.Equal(t, "ACME_GOOGLE_API_KEY", provider["api-key-env"])
	models := provider["models"].(map[string]any)
	require.Contains(t, models, "existing-model")
	require.Contains(t, models, "gemini-3.0-pro")
	require.Equal(t, []any{"./existing-skills"}, m["skills-dirs"])

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(data), "# user config")
	require.Contains(t, string(data), "# keep this comment")
	require.Less(t,
		strings.Index(string(data), "existing-model"),
		strings.Index(string(data), "gemini-3.0-pro"),
	)
}

func TestMergeSettingsYAMLReplacesSequencesScalarsAndNodeKinds(t *testing.T) {
	path := writeTestConfig(t, `skills-dirs:
  - ./old
custom-value:
  nested: old
default-model: old-model
`)

	require.NoError(t, MergeSettingsYAML(path, []byte(`skills-dirs:
  - ./one
  - ./two
custom-value:
  - replacement
default-model: null
`)))

	m := loadAsMap(t, path)
	require.Equal(t, []any{"./one", "./two"}, m["skills-dirs"])
	require.Equal(t, []any{"replacement"}, m["custom-value"])
	require.Contains(t, m, "default-model")
	require.Nil(t, m["default-model"])
}

func TestMergeSettingsYAMLBootstrapsDefaultFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, WriteDefaultFile(path))

	require.NoError(t, MergeSettingsYAML(path, []byte("default-api: ollama\n")))

	m := loadAsMap(t, path)
	require.Equal(t, "ollama", m["default-api"])
	require.Contains(t, m, "format-text")
}

func TestMergeSettingsYAMLInsertsNewTopLevelKeysInTemplateOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, WriteDefaultFile(path))

	require.NoError(t, MergeSettingsYAML(path, []byte("default-model: gemini\n")))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)
	defaultAPI := strings.Index(content, "\ndefault-api: openai")
	defaultModel := strings.Index(content, "\ndefault-model: gemini")
	formatText := strings.Index(content, "\nformat-text:")
	require.NotEqual(t, -1, defaultAPI)
	require.NotEqual(t, -1, defaultModel)
	require.NotEqual(t, -1, formatText)
	require.Less(t, defaultAPI, defaultModel)
	require.Less(t, defaultModel, formatText)
}

func TestSaveFieldPathsInsertsNewTopLevelKeysInTemplateOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mods.yml")
	require.NoError(t, WriteDefaultFile(path))

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{
			Path:  []string{"default-model"},
			Value: "deepseek-v4-flash",
		}}))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)
	defaultAPI := strings.Index(content, "\ndefault-api: openai")
	defaultModel := strings.Index(content, "\ndefault-model: deepseek-v4-flash")
	formatText := strings.Index(content, "\nformat-text:")
	require.NotEqual(t, -1, defaultAPI)
	require.NotEqual(t, -1, defaultModel)
	require.NotEqual(t, -1, formatText)
	require.Less(t, defaultAPI, defaultModel)
	require.Less(t, defaultModel, formatText)
	require.NotContains(t, content, "# default-model: your-model")
	require.Contains(t, content,
		"# Default model name or alias configured under the active provider\n"+
			"default-model: deepseek-v4-flash\n\n"+
			"# -----------------------------------------------------------------------------\n"+
			"# Formatting",
	)
}

func TestSaveFieldPathsRepairsPreviouslyAppendedTemplateSetting(t *testing.T) {
	path := writeTestConfig(t, `# Core
# Active provider
default-api: deepseek
# Default model
# default-model: your-model

default-model: misplaced
# Formatting
format-text: {}
`)

	require.NoError(t, SaveFieldPaths(path, []FieldUpdate{
		{
			Path:  []string{"default-model"},
			Value: "deepseek-v4-flash",
		}}))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, `# Core
# Active provider
default-api: deepseek
# Default model
default-model: deepseek-v4-flash

# Formatting
format-text: {}
`, string(data))
}

func TestMergeSettingsYAMLAppendsNestedKeysInExistingOrder(t *testing.T) {
	path := writeTestConfig(t, `apis:
  custom:
    models:
      existing: {}
`)

	require.NoError(t, MergeSettingsYAML(path, []byte(`apis:
  custom:
    models:
      added: {}
`)))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)
	require.Less(t,
		strings.Index(content, "existing"),
		strings.Index(content, "added"),
	)
}

func TestMergeSettingsYAMLWritesTwoSpaceIndent(t *testing.T) {
	path := writeTestConfig(t, `apis:
  custom:
    models: {}
`)

	require.NoError(t, MergeSettingsYAML(path, []byte(`apis:
  custom:
    api-key-env: CUSTOM_API_KEY
`)))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)
	require.Contains(t, content, "  custom:\n    models: {}\n    api-key-env: CUSTOM_API_KEY")
	require.NotContains(t, content, "    custom:")
}

func TestMergeSettingsYAMLRejectsInvalidPatchWithoutChangingFile(t *testing.T) {
	tests := map[string]string{
		"empty":                "",
		"empty mapping":        "{}",
		"sequence root":        "- default-api\n- openai\n",
		"scalar root":          "default-api",
		"multiple documents":   "default-api: openai\n---\ndefault-api: ollama\n",
		"invalid YAML":         "apis: [",
		"invalid config shape": "apis:\n  custom:\n    models: model-name\n",
	}

	for name, patch := range tests {
		t.Run(name, func(t *testing.T) {
			original := []byte("# untouched\ndefault-api: openai\n")
			path := writeTestConfig(t, string(original))

			require.Error(t, MergeSettingsYAML(path, []byte(patch)))

			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, original, after)
		})
	}
}

func TestMergeSettingsYAMLRejectsInvalidExistingConfig(t *testing.T) {
	original := []byte("apis: [")
	path := writeTestConfig(t, string(original))

	require.Error(t, MergeSettingsYAML(path, []byte("default-api: openai\n")))

	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, after)
}

func TestMergeSettingsYAMLRejectsInvalidReviewModeWithoutChangingFile(t *testing.T) {
	original := []byte("# untouched\nreview-mode: auto\n")
	path := writeTestConfig(t, string(original))

	err := MergeSettingsYAML(path, []byte("review-mode: sometimes\n"))
	require.ErrorContains(t, err, "invalid review mode")

	after, readErr := os.ReadFile(path)
	require.NoError(t, readErr)
	require.Equal(t, original, after)
}

func TestSaveFieldPathsValidatesBeforeReplacingFile(t *testing.T) {
	original := []byte("# untouched\nreview-mode: auto\n")
	path := writeTestConfig(t, string(original))

	err := SaveFieldPaths(path, []FieldUpdate{
		{
			Path:  []string{"review-mode"},
			Value: "sometimes",
		}})
	require.ErrorContains(t, err, "invalid review mode")

	after, readErr := os.ReadFile(path)
	require.NoError(t, readErr)
	require.Equal(t, original, after)
}

func TestSettingsWritersRejectInvalidFilesystemMode(t *testing.T) {
	tests := map[string]func(string) error{
		"merge": func(path string) error {
			return MergeSettingsYAML(path, []byte("builtin-tools:\n  filesystem: sometimes\n"))
		},
		"field update": func(path string) error {
			return SaveFieldPaths(path, []FieldUpdate{
				{
					Path:  []string{"builtin-tools", "filesystem"},
					Value: "sometimes",
				}})
		},
	}
	for name, write := range tests {
		t.Run(name, func(t *testing.T) {
			original := []byte("builtin-tools:\n  filesystem: auto\n")
			path := writeTestConfig(t, string(original))

			err := write(path)
			require.ErrorContains(t, err, "invalid builtin-tools.filesystem mode")

			after, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			require.Equal(t, original, after)
		})
	}
}

func TestHasAPIKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")

	t.Run("ollama is always OK", func(t *testing.T) {
		c := &Config{}
		c.API = "ollama"
		require.True(t, HasAPIKey(c))
	})

	t.Run("direct api-key field", func(t *testing.T) {
		c := &Config{}
		c.API = "openai"
		c.APIs = []API{{Name: "openai", APIKey: "sk-test"}}
		require.True(t, HasAPIKey(c))
	})

	t.Run("env var set", func(t *testing.T) {
		t.Setenv("MY_OPENAI_KEY", "sk-from-env")
		c := &Config{}
		c.API = "openai"
		c.APIs = []API{{Name: "openai", APIKeyEnv: "MY_OPENAI_KEY"}}
		require.True(t, HasAPIKey(c))
	})

	t.Run("env var configured but not set", func(t *testing.T) {
		t.Setenv("MISSING_KEY", "")
		c := &Config{}
		c.API = "openai"
		c.APIs = []API{{Name: "openai", APIKeyEnv: "MISSING_KEY"}}
		require.False(t, HasAPIKey(c))
	})

	t.Run("no key at all", func(t *testing.T) {
		c := &Config{}
		c.API = "deepseek"
		c.APIs = []API{{Name: "deepseek", APIKeyEnv: "DEFINITELY_NOT_SET_KEY_XYZ"}}
		require.False(t, HasAPIKey(c))
	})

	t.Run("api-key-cmd", func(t *testing.T) {
		c := &Config{}
		c.API = "openai"
		c.APIs = []API{{Name: "openai", APIKeyCmd: "rbw get openai"}}
		require.True(t, HasAPIKey(c))
	})
}

func TestThemeHelpCoversInteractivePanels(t *testing.T) {
	require.Contains(t, Help["theme"], "forms and panels")
}
