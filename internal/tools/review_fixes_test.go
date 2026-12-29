package tools

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestBoundedOutputPreservesSplitUTF8AndUTF16(t *testing.T) {
	t.Run("UTF-8 multi-byte characters split across head and tail stay valid UTF-8", func(t *testing.T) {
		out := newBoundedOutput(commandOutputLimit)
		// 16384 % 3 == 1, so repeating 3-byte Chinese runes splits a rune at byte 16384.
		line := strings.Repeat("中文测试数据", 10) + "\n"
		for i := 0; i < 400; i++ {
			_, err := out.Write([]byte(line))
			require.NoError(t, err)
		}
		snap := out.Snapshot()
		require.True(t, snap.Truncated)
		require.True(t, utf8.ValidString(snap.Text))
		require.Contains(t, snap.Text, "中文测试数据")
		require.Contains(t, out.LastLine(), "中文测试数据")
	})

	t.Run("UTF-16LE output over limit decodes both head and tail cleanly", func(t *testing.T) {
		out := newBoundedOutput(128)
		var buf bytes.Buffer
		buf.Write([]byte{0xff, 0xfe})
		text := "HEADER-LINE\n" + strings.Repeat("middle-padding-0123456789\n", 20) + "FINAL-TAIL-LINE\n"
		for _, u := range utf16.Encode([]rune(text)) {
			_ = binary.Write(&buf, binary.LittleEndian, u)
		}
		_, err := out.Write(buf.Bytes())
		require.NoError(t, err)
		snap := out.Snapshot()
		require.True(t, snap.Truncated)
		require.Contains(t, snap.Text, "HEADER-LINE")
		require.Contains(t, snap.Text, "FINAL-TAIL-LINE")
		require.NotContains(t, snap.Text, "\x00")
		require.Equal(t, "FINAL-TAIL-LINE", out.LastLine())
	})
}

func TestValidatePatchPathsIgnoresHunkBodyDashes(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "query.sql"), []byte("-- Fetch active users\nSELECT 1;\n"), 0o600))

	patch := strings.Join([]string{
		"diff --git a/query.sql b/query.sql",
		"--- a/query.sql",
		"+++ b/query.sql",
		"@@ -1,2 +1,3 @@",
		"--- Fetch active users",
		"+-- Fetch all active users",
		"+++ Extra marker line",
		" SELECT 1;",
	}, "\n")
	require.NoError(t, validatePatchPaths(context.Background(), root, patch))

	escapePatch := strings.Join([]string{
		"diff --git a/query.sql b/query.sql",
		"--- a/query.sql",
		"+++ b/../outside.sql",
		"@@ -1,1 +1,1 @@",
		"-a",
		"+b",
	}, "\n")
	require.ErrorContains(t, validatePatchPaths(context.Background(), root, escapePatch), "outside authorized directories")
}

func TestImageScanSkipsDependencyDirsAndPoppedDirChanges(t *testing.T) {
	r, root := imageRegistry(t)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "node_modules", "pkg"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".git", "objects"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "aaa_done"), 0o700))
	writeTestImage(t, filepath.Join(root, "node_modules", "pkg", "ignored.png"))
	writeTestImage(t, filepath.Join(root, ".git", "objects", "ignored2.png"))
	writeTestImage(t, filepath.Join(root, "aaa_done", "first.png"))
	writeTestImage(t, filepath.Join(root, "zzz_keep.png"))

	page1 := scanPage(t, r, map[string]any{"path": ".", "recursive": true, "limit": 1})
	require.False(t, page1.Complete)
	// Touch a directory that was already popped off the stack (aaa_done).
	stamp := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(filepath.Join(root, "aaa_done"), stamp, stamp))

	page2 := scanPage(t, r, map[string]any{"path": ".", "recursive": true, "limit": 10, "cursor": page1.NextCursor})
	require.True(t, page2.Complete)
	all := append(page1.Paths, page2.Paths...)
	require.Len(t, all, 2)
	for _, p := range all {
		require.NotContains(t, p, "node_modules")
		require.NotContains(t, p, ".git")
	}
}
