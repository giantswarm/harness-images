//go:build unix

package procutil_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/harness-images/harnesses/omp/internal/procutil"
)

func TestReplacePrivateFileIsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "config.json")

	require.NoError(t, procutil.ReplacePrivateFile(path, []byte("one")))
	require.NoError(t, procutil.ReplacePrivateFile(path, []byte("two")))

	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "two", string(contents))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	dir, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), dir.Mode().Perm())
}

func TestEnsurePrivateDirRejectsASymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	require.NoError(t, os.Mkdir(target, 0o700))
	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(target, link))

	require.Error(t, procutil.EnsurePrivateDir(link))
}

func TestBoundedBufferKeepsThePrefix(t *testing.T) {
	buffer := procutil.NewBoundedBuffer(3)

	written, err := buffer.Write([]byte("abcdef"))
	require.NoError(t, err)
	require.Equal(t, 6, written)
	require.Equal(t, "abc", buffer.String())
}

func TestTerminateProcessGroupStopsTheGroup(t *testing.T) {
	command := exec.CommandContext(t.Context(), "sleep", "60")
	procutil.ConfigureProcessGroup(command)
	require.NoError(t, command.Start())

	require.NoError(t, procutil.TerminateProcessGroup(command.Process))
	require.Error(t, command.Wait())
}
