package workflow

import (
	"os"
	"strings"
	"testing"
)

// SHA256SUMS pins every file copied from the engine's contract: a change to
// one of them must refresh it (see README.md).
func TestChecksums(t *testing.T) {
	raw, err := os.ReadFile("SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) < 14 {
		t.Fatalf("only %d files are pinned", len(lines))
	}
	for _, line := range lines {
		sum, name, _ := strings.Cut(line, "  ")
		file, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := Hash(file); got != sum {
			t.Errorf("%s: SHA256SUMS has %s, the file is %s", name, sum, got)
		}
	}
}
