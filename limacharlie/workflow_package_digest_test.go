package limacharlie

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

// packageFixtureSHA256 is the package digest of workflow/testdata/package.
// The Python SDK's tests hold the same project, byte for byte, and assert the
// same digest, so both SDKs name a package identically.
const packageFixtureSHA256 = "1fbe1eaf53e4d73e5051e906682bfdc6ce67d0c15ce34fed9a33eb4c78648537"

// This pins PackageSHA256 over entries the test builds from the fixture's
// files by the documented rule. The Go SDK has no directory inventory to run
// instead: Publish takes a bundle whose manifest lists the sources. The Python
// SDK's test runs its real directory inventory over the same files and
// asserts the same digest.
func TestPackageSHA256MatchesSharedFixture(t *testing.T) {
	dir := filepath.Join("workflow", "testdata", "package")
	entry := func(role, path, file string) wf.SourceEntry {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
		require.NoError(t, err)
		sum := sha256.Sum256(raw)
		return wf.SourceEntry{Role: role, Path: path, Size: uint64(len(raw)), SHA256: hex.EncodeToString(sum[:])}
	}
	// workflow.toml includes flow.py and schemas/*.json; the project files
	// are sources too, except the suite and the two locks.
	var entries []wf.SourceEntry
	for _, f := range []string{"flow.py", "pyproject.toml", "schemas/config.json", "schemas/event.json", "workflow.toml"} {
		entries = append(entries, entry("source", f, f))
	}
	entries = append(entries,
		entry("project", "", "workflow.toml"),
		entry("lock", "", "workflow.lock"),
		entry("pylock", "", "pylock.toml"),
		entry("suite", "", "tests/workflow.json"),
	)
	got, err := PackageSHA256(entries)
	require.NoError(t, err)
	require.Equal(t, packageFixtureSHA256, got)

	// Order does not matter.
	reversed := make([]wf.SourceEntry, len(entries))
	for i, e := range entries {
		reversed[len(entries)-1-i] = e
	}
	got, err = PackageSHA256(reversed)
	require.NoError(t, err)
	require.Equal(t, packageFixtureSHA256, got)
}
