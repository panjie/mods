package tooling

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"

	"github.com/panjie/mods/internal/approval"
	cfgpkg "github.com/panjie/mods/internal/config"
	"github.com/panjie/mods/internal/selfhelp"
	"github.com/panjie/mods/internal/skills"
	toolregistry "github.com/panjie/mods/internal/tools"
	"github.com/panjie/mods/internal/websearch"
	"github.com/stretchr/testify/require"
)

func TestBuiltinSpecs(t *testing.T) {
	got, err := BuiltinSpecs()
	if err != nil {
		t.Fatalf("BuiltinSpecs: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("BuiltinSpecs returned no tools")
	}
	// Cross-platform builtins that must always be present (the shell tool is
	// platform-specific: powershell_run on Windows, shell_run elsewhere).
	want := map[string]bool{
		"http_download": false,
		"fs_read_file":  false,
		"fs_write_file": false,
		"fs_replace":    false,
		"mods_help":     false,
		"search_skills": false,
		"web_search":    false,
		"web_fetch":     false,
	}
	if runtime.GOOS == "windows" {
		want["powershell_run"] = false
	} else {
		want["shell_run"] = false
	}
	seen := map[string]bool{}
	for _, info := range got {
		if info.Name == "" {
			t.Errorf("result contains a tool with an empty name")
			continue
		}
		if seen[info.Name] {
			t.Errorf("duplicate tool name: %s", info.Name)
		}
		seen[info.Name] = true
		if _, ok := want[info.Name]; ok {
			want[info.Name] = true
		}
		if info.Kind == "" {
			t.Errorf("tool %q has empty Kind", info.Name)
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("expected builtin tool %q not listed", name)
		}
	}
	names := make([]string, 0, len(got))
	for _, info := range got {
		names = append(names, info.Name)
	}
	sort.Strings(names)
	t.Logf("builtins (%d): %v", len(got), names)

	originalName := got[0].Name
	got[0].Name = "mutated"
	again, err := BuiltinSpecs()
	require.NoError(t, err)
	require.Equal(t, originalName, again[0].Name)
}

func TestBuildRegistryRegistersLoadSkillWhenCatalogNonEmpty(t *testing.T) {
	root := t.TempDir()
	skillPath := filepath.Join(root, "demo", "SKILL.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(skillPath), 0o700))
	require.NoError(t, os.WriteFile(skillPath, []byte("---\nname: demo\ndescription: Demo.\n---\n\nbody.\n"), 0o600))
	catalog, err := skills.Scan(root)
	require.NoError(t, err)
	require.Len(t, catalog, 1)

	cfg := cfgpkg.Default()
	cfg.SkillsDirs = []string{root}
	reg, err := BuildRegistry(context.Background(), &cfg, websearch.Config{}, "", catalog)
	require.NoError(t, err)
	_, ok := reg.Tool("load_skill")
	require.True(t, ok, "load_skill must be registered when catalog is non-empty")
}

func TestBuildRegistrySkipsLoadSkillWhenCatalogEmpty(t *testing.T) {
	cfg := cfgpkg.Default()
	reg, err := BuildRegistry(context.Background(), &cfg, websearch.Config{}, "", nil)
	require.NoError(t, err)
	_, ok := reg.Tool("load_skill")
	require.False(t, ok, "load_skill must NOT be registered when catalog is empty")
	_, ok = reg.Tool("mods_help")
	require.True(t, ok, "mods_help must be registered independently of skills")
}

func TestWebFetchAvailableWithoutSearchShellOrFilesystem(t *testing.T) {
	cfg := cfgpkg.Default()
	cfg.WebSearch = false
	cfg.BuiltinTools.Shell = false
	cfg.BuiltinTools.Filesystem = cfgpkg.FilesystemNever
	reg, err := BuildRegistry(context.Background(), &cfg, websearch.Config{}, "read a document", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reg.Close()) })
	tool, ok := reg.Tool("web_fetch")
	require.True(t, ok)
	require.True(t, tool.Capabilities.ReadOnly)
	require.Contains(t, tool.Spec.Description, "do not invoke browser skills or browser commands")
	_, ok = reg.Tool("web_search")
	require.False(t, ok)
}

func TestBuildRegistryPassesSharedReferenceToModsHelp(t *testing.T) {
	cfg := cfgpkg.Default()
	reference := selfhelp.NewReference(selfhelp.Catalog{
		Settings: []selfhelp.Setting{{
			Path: "generated-setting", ValueType: "string", Description: "Generated description.",
		}},
	})
	reg, err := BuildRegistry(
		context.Background(),
		&cfg,
		websearch.Config{},
		"",
		nil,
		toolregistry.InteractionHandlers{SelfHelp: reference},
	)
	require.NoError(t, err)
	result, err := reg.Call(
		context.Background(),
		toolregistry.ModsHelpToolName,
		[]byte(`{"topic":"config"}`),
	)
	require.NoError(t, err)
	require.Contains(t, result, "`generated-setting`")
	require.Contains(t, result, "Generated description.")
}

func TestBuildRegistryFilesystemUsesApprovalSafeDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("/tmp is a POSIX safe directory")
	}

	probe, err := os.CreateTemp("/tmp", "mods-safe-dir-*.txt")
	require.NoError(t, err)
	target := probe.Name()
	require.NoError(t, probe.Close())
	require.NoError(t, os.Remove(target))
	t.Cleanup(func() { _ = os.Remove(target) })

	cfg := cfgpkg.Default()
	cfg.BuiltinTools.Filesystem = cfgpkg.FilesystemAlways
	reg, err := BuildRegistry(context.Background(), &cfg, websearch.Config{}, "", nil)
	require.NoError(t, err)

	args, err := json.Marshal(map[string]string{"path": target, "content": "safe-dir consistency"})
	require.NoError(t, err)
	_, err = reg.Call(context.Background(), "fs_write_file", args)
	require.Error(t, err, "safe directories do not bypass exact-call grants")
	require.NoFileExists(t, target)
	prepared, err := reg.PrepareAccess(context.Background(), "fs_write_file", args)
	require.NoError(t, err)
	require.NotNil(t, prepared)
	require.Equal(t, approval.DecisionAllow, approval.ClassifyAccess(prepared.Intent, approval.Scope{Value: cfg.ResolveWorkingDir().Canonical}, approval.SafeDirs(), approval.ReviewAuto))
	_, err = reg.Call(toolregistry.WithExecutionGrant(context.Background(), prepared), "fs_write_file", args)
	require.NoError(t, err, "an approved safe-directory write must be executable")

	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "safe-dir consistency", string(got))
}

func TestBuildRegistryFilesystemDoesNotAllowLoadedSkillDir(t *testing.T) {
	toolDir := t.TempDir()
	cwd, err := os.Getwd()
	require.NoError(t, err)
	skillsRoot, err := os.MkdirTemp(cwd, ".mods-test-skills-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(skillsRoot) })
	skillPath := filepath.Join(skillsRoot, "demo", "SKILL.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(skillPath), 0o700))
	require.NoError(t, os.WriteFile(skillPath, []byte("---\nname: demo\ndescription: Demo.\n---\n\nbody.\n"), 0o600))
	catalog, err := skills.Scan(skillsRoot)
	require.NoError(t, err)
	require.Len(t, catalog, 1)

	cfg := cfgpkg.Default()
	cfg.BuiltinTools.Filesystem = cfgpkg.FilesystemAlways
	cfg.WorkingDir = toolDir
	reg, err := BuildRegistry(context.Background(), &cfg, websearch.Config{}, "", catalog)
	require.NoError(t, err)

	target := filepath.Join(skillsRoot, "demo", "generated.txt")
	args, err := json.Marshal(map[string]string{"path": target, "content": "not-safe"})
	require.NoError(t, err)
	_, err = reg.Call(context.Background(), "fs_write_file", args)
	require.ErrorIs(t, err, toolregistry.ErrMissingWriteGrant)
}

func TestBuildRegistryRegistersTodoWrite(t *testing.T) {
	cfg := cfgpkg.Default()
	reg, err := BuildRegistry(context.Background(), &cfg, websearch.Config{}, "", nil)
	require.NoError(t, err)
	_, ok := reg.Tool("todo_write")
	require.True(t, ok, "todo_write must be registered unconditionally")
}

func TestBuiltinSpecsIncludesTodoWrite(t *testing.T) {
	specs, err := BuiltinSpecs()
	require.NoError(t, err)
	found := false
	for _, s := range specs {
		if s.Name == "todo_write" {
			found = true
			require.True(t, s.ReadOnly, "todo_write must be ReadOnly")
		}
	}
	require.True(t, found, "todo_write must appear in --list-tools output")
}

func TestBuiltinSpecsIncludesLoadSkill(t *testing.T) {
	specs, err := BuiltinSpecs()
	require.NoError(t, err)
	found := false
	for _, s := range specs {
		if s.Name == "load_skill" {
			found = true
			require.True(t, s.ReadOnly, "load_skill must be ReadOnly")
		}
	}
	require.True(t, found, "load_skill must appear in --list-tools output")
}

func TestBuiltinSpecsIncludesSkillDiscoveryButExcludesInstallTools(t *testing.T) {
	specs, err := BuiltinSpecs()
	require.NoError(t, err)
	have := map[string]bool{}
	for _, s := range specs {
		have[s.Name] = true
	}
	require.True(t, have["search_skills"], "search_skills must appear in --list-tools")
	require.False(t, have["install_skill"], "install_skill must not appear in --list-tools")
	require.False(t, have["thinking_note"], "removed thinking_note must not appear in --list-tools")
}

// TestBuiltinCatalogueCoversEveryRuntimeTool is the drift guard for the built-in
// tool table. Runtime registration and the --list-tools catalogue walk the same
// table, so with every built-in enabled the catalogue must name at least every
// tool the runtime can register. Before the table existed, the two registration
// chains were hand-copied and could disagree silently.
func TestBuiltinCatalogueCoversEveryRuntimeTool(t *testing.T) {
	runtimeRegistry := runtimeEnabledBuiltinRegistry(t)

	specs, err := BuiltinSpecs()
	require.NoError(t, err)
	listed := make(map[string]bool, len(specs))
	for _, spec := range specs {
		listed[spec.Name] = true
	}

	runtimeSpecs := runtimeRegistry.Specs()
	require.NotEmpty(t, runtimeSpecs)
	for _, spec := range runtimeSpecs {
		require.Truef(t, listed[spec.Name],
			"--%s: tool is registered at runtime but missing from the --list-tools catalogue", spec.Name)
	}
}

// runtimeEnabledBuiltinRegistry registers every built-in through the runtime
// path with all features enabled and stub handlers, so the guard above compares
// the widest runtime surface with the catalogue.
func runtimeEnabledBuiltinRegistry(t *testing.T) *toolregistry.Registry {
	t.Helper()
	cfg := cfgpkg.Default()
	cfg.BuiltinTools.Filesystem = cfgpkg.FilesystemAlways
	cfg.BuiltinTools.Shell = true
	cfg.WebSearch = true

	registry := toolregistry.NewRegistry()
	env := builtinEnv{
		registry: registry,
		cfg:      &cfg,
		root:     t.TempDir(),
		skills:   []skills.Skill{{Name: "demo", Description: "Demo."}},
		handlers: toolregistry.InteractionHandlers{
			UserInput: func(context.Context, toolregistry.UserInputRequest) (toolregistry.UserInputResponse, error) {
				return toolregistry.UserInputResponse{}, nil
			},
		},
	}
	require.NoError(t, registerBuiltins(env, false))
	return registry
}

// TestBuiltinTableEntriesRegisterSomething guards each table entry on its own.
// Catalogue mode deliberately swallows a registration error (listing must not
// break on one tool), so an entry whose stub registration started failing would
// silently vanish from --list-tools; this asserts every entry still produces at
// least one tool.
func TestBuiltinTableEntriesRegisterSomething(t *testing.T) {
	var cfg cfgpkg.Config
	for _, tool := range builtinTools() {
		t.Run(tool.group, func(t *testing.T) {
			registry := toolregistry.NewRegistry()
			require.NoError(t, tool.register(builtinEnv{registry: registry, cfg: &cfg}))
			require.NotEmpty(t, registry.Specs(), "entry %q registered no tools", tool.group)
		})
	}
}

func TestImageIntentEnablesFilesystem(t *testing.T) {
	for _, prompt := range []string{"找出包含目标文字的图片", "检查照片", "read screenshot", "inspect a.webp"} {
		require.True(t, PromptLooksFileRelated(prompt), prompt)
	}
}

func TestDeepSeekStandaloneToolPolicy(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "fixture-key")
	for _, tc := range []struct {
		enabled    bool
		filesystem cfgpkg.FilesystemMode
		want       bool
	}{
		{false, cfgpkg.FilesystemAlways, false},
		{true, cfgpkg.FilesystemAuto, true},
		{true, cfgpkg.FilesystemNever, false},
	} {
		cfg := cfgpkg.Default()
		cfg.DeepSeekTools = tc.enabled
		cfg.BuiltinTools.Filesystem = tc.filesystem
		cfg.WorkingDir = t.TempDir()
		cfg.MCPServers = nil
		reg, err := BuildRegistry(context.Background(), &cfg, websearch.Config{}, "hello", nil)
		require.NoError(t, err)
		for _, name := range []string{"document_read", "audio_transcribe"} {
			tool, ok := reg.Tool(name)
			require.Equal(t, tc.want, ok)
			if ok {
				require.True(t, tool.Capabilities.ReadOnly)
				require.Equal(t, toolregistry.TimeoutPolicySelf, reg.TimeoutPolicy(name))
			}
		}
		require.NoError(t, reg.Close())
	}
	cfg := cfgpkg.Default()
	cfg.WebFetchProvider = "typo"
	cfg.MCPServers = nil
	_, err := BuildRegistry(context.Background(), &cfg, websearch.Config{}, "", nil)
	require.ErrorContains(t, err, "web-fetch-provider")
	specs, err := BuiltinSpecs()
	require.NoError(t, err)
	names := map[string]bool{}
	for _, s := range specs {
		names[s.Name] = true
	}
	require.True(t, names["document_read"])
	require.True(t, names["audio_transcribe"])
}

func TestBuildRegistrySkipsMissingWorkingDir(t *testing.T) {
	cfg := cfgpkg.Default()
	cfg.WorkingDir = filepath.Join(t.TempDir(), "missing-cwd")
	cfg.MCPServers = nil
	reg, err := BuildRegistry(context.Background(), &cfg, websearch.Config{}, "这个项目有几个分支", nil)
	require.NoError(t, err)
	defer func() { _ = reg.Close() }()

	_, hasRead := reg.Tool("fs_read_file")
	_, hasImages := reg.Tool("fs_find_images")
	_, hasMedia := reg.Tool("fs_find_media")
	require.False(t, hasRead)
	require.False(t, hasImages)
	require.False(t, hasMedia)
}
