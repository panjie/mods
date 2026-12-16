//go:build windows

package tooling

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	cfgpkg "github.com/panjie/mods/internal/config"
	"github.com/panjie/mods/internal/pathutil"
	"github.com/panjie/mods/internal/websearch"
	"github.com/stretchr/testify/require"
)

func TestBuildRegistryThroughWindowsJunction(t *testing.T) {
	targetRoot := t.TempDir()
	project := filepath.Join(targetRoot, "repo")
	require.NoError(t, os.MkdirAll(project, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(project, "AGENTS.md"), []byte("rules\n"), 0o600))

	junction := filepath.Join(t.TempDir(), "dev")
	cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", junction, targetRoot)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("directory junction creation unavailable: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	t.Cleanup(func() { _ = os.Remove(junction) })

	junctionProject := filepath.Join(junction, "repo")
	wantCanonical, err := pathutil.EvalSymlinks(project)
	require.NoError(t, err)

	cfg := cfgpkg.Default()
	cfg.WorkingDir = junctionProject
	cfg.MCPServers = nil
	wd := cfg.ResolveWorkingDir()
	require.Equal(t, wantCanonical, wd.Canonical)
	require.Equal(t, filepath.Clean(junctionProject), wd.Display)

	reg, err := BuildRegistry(context.Background(), &cfg, websearch.Config{}, "这个项目有几个分支", nil)
	require.NoError(t, err)
	defer func() { _ = reg.Close() }()

	for _, name := range []string{"fs_read_file", "fs_find_images", "fs_find_media"} {
		_, ok := reg.Tool(name)
		require.True(t, ok, "expected %s to register for junction working dir", name)
	}

	args, err := json.Marshal(map[string]string{"path": filepath.Join(junctionProject, "AGENTS.md")})
	require.NoError(t, err)
	got, err := reg.Call(context.Background(), "fs_read_file", args)
	require.NoError(t, err)
	require.Contains(t, got, "rules")
}
