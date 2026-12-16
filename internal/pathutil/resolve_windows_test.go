//go:build windows

package pathutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func createJunction(t *testing.T, link, target string) {
	t.Helper()
	cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("directory junction creation unavailable: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	t.Cleanup(func() {
		// Remove the junction reparse point itself, never its target contents.
		_ = os.Remove(link)
	})
}

func TestWindowsDirectoryJunctionResolution(t *testing.T) {
	targetRoot := t.TempDir()
	sub := filepath.Join(targetRoot, "sub")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	dataFile := filepath.Join(sub, "data.txt")
	require.NoError(t, os.WriteFile(dataFile, []byte("hello"), 0o600))

	wantTarget, err := EvalSymlinks(targetRoot)
	require.NoError(t, err)
	wantSub := filepath.Join(wantTarget, "sub")
	wantData := filepath.Join(wantSub, "data.txt")

	linkDir := t.TempDir()
	junction := filepath.Join(linkDir, "dev-link")
	createJunction(t, junction, targetRoot)

	gotJunction, err := EvalSymlinks(junction)
	require.NoError(t, err)
	require.Equal(t, wantTarget, gotJunction)

	gotSub, err := EvalSymlinks(filepath.Join(junction, "sub"))
	require.NoError(t, err)
	require.Equal(t, wantSub, gotSub)

	gotData, err := ResolveThroughExistingParent(filepath.Join(junction, "sub", "data.txt"))
	require.NoError(t, err)
	require.Equal(t, wantData, gotData)

	gotMissing, err := ResolveThroughExistingParent(filepath.Join(junction, "sub", "missing", "new.txt"))
	require.NoError(t, err)
	require.Equal(t, filepath.Join(wantSub, "missing", "new.txt"), gotMissing)

	require.Equal(t, LocationWorkingDir, Location(filepath.Join(junction, "sub", "data.txt"), wantTarget, nil))

	_, err = EvalSymlinks(filepath.Join(junction, "no-such-dir"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestWindowsCrossVolumeJunctionResolution(t *testing.T) {
	cwd, err := os.Getwd()
	require.NoError(t, err)
	linkDir := t.TempDir()
	if strings.EqualFold(filepath.VolumeName(cwd), filepath.VolumeName(linkDir)) {
		t.Skip("single-volume test environment; cross-volume junction requires distinct drives")
	}

	// Point a junction on temp's volume (e.g. C:) at the parent of cwd on another
	// volume (e.g. D:) so resolving a descendant crosses volumes like C:\Users\u\dev\repo -> D:\dev\repo.
	targetParent := filepath.Dir(cwd)
	childName := filepath.Base(cwd)
	wantChild, err := EvalSymlinks(cwd)
	require.NoError(t, err)

	junction := filepath.Join(linkDir, "xvol")
	createJunction(t, junction, targetParent)

	gotChild, err := EvalSymlinks(filepath.Join(junction, childName))
	require.NoError(t, err)
	require.Equal(t, wantChild, gotChild)

	gotNested, err := ResolveThroughExistingParent(filepath.Join(junction, childName, "nonexistent", "file.txt"))
	require.NoError(t, err)
	require.Equal(t, filepath.Join(wantChild, "nonexistent", "file.txt"), gotNested)
}
