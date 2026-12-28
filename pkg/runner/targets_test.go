package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pipeWith returns the read end of a pipe holding content, standing in for
// piped stdin.
func pipeWith(t *testing.T, content string) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	_, err = w.WriteString(content)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// withTargetsFile sets -f to a temp file holding content for one test.
func withTargetsFile(t *testing.T, content string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "targets.txt")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	orig := targetsFile
	targetsFile = path
	t.Cleanup(func() { targetsFile = orig })
}

func TestLoadTargets_FileOnly(t *testing.T) {
	withTargetsFile(t, "https://a.example\nhttps://b.example\n")

	got, err := loadTargets(nil, pipeWith(t, "https://from-stdin.example\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.example", "https://b.example"}, got,
		"-f alone reads the file and does not fall back to stdin")
}

func TestLoadTargets_FileAndArgs(t *testing.T) {
	withTargetsFile(t, "https://file.example\n")

	got, err := loadTargets([]string{"https://arg.example"}, pipeWith(t, ""))
	require.NoError(t, err)
	assert.Equal(t, []string{"https://arg.example", "https://file.example"}, got,
		"-f plus an argument keeps both")
}

func TestLoadTargets_AllSources(t *testing.T) {
	withTargetsFile(t, "https://file.example\n")

	got, err := loadTargets([]string{"https://arg.example", "-"}, pipeWith(t, "https://stdin.example\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"https://arg.example", "https://file.example", "https://stdin.example"}, got)
}

func TestLoadTargets_Args(t *testing.T) {
	got, err := loadTargets([]string{"https://a.example", "https://b.example"}, pipeWith(t, "https://stdin.example\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.example", "https://b.example"}, got, "arguments alone never read stdin")
}

func TestLoadTargets_DashReadsStdin(t *testing.T) {
	got, err := loadTargets([]string{"-"}, pipeWith(t, "https://a.example\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.example"}, got)
}

func TestLoadTargets_PipedStdinWithoutArgs(t *testing.T) {
	got, err := loadTargets(nil, pipeWith(t, "https://a.example\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.example"}, got)

	got, err = loadTargets(nil, pipeWith(t, ""))
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestLoadTargets_MissingFile(t *testing.T) {
	orig := targetsFile
	targetsFile = filepath.Join(t.TempDir(), "missing.txt")
	t.Cleanup(func() { targetsFile = orig })

	_, err := loadTargets(nil, pipeWith(t, ""))
	assert.ErrorContains(t, err, "opening targets file")
}

func TestReadTargetsFromReader_SkipsBlankAndComments(t *testing.T) {
	got, err := readTargetsFromReader(pipeWith(t, "# lab hosts\n\n  https://a.example  \n\t\n#https://skipped.example\nhost:8080\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.example", "host:8080"}, got)
}
