package host_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/urmzd/humagen-sdk/sandbox/isolate/host"
)

func TestProtected(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(".git", filepath.Join(dir, "innocent")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"a.txt": false, "src/header": false, ".github/workflows/ci.yml": false, ".gitignore": false,
		".git/config": true, ".GIT/hooks/x": true, "sub/.git": true, "innocent/config": true,
		"docs/HEAD": true, "docs/head": true, ".claude/settings.json": true, "a/.vscode/tasks.json": true, ".mcp.json": true,
	} {
		if got := host.Protected(dir, path); got != want {
			t.Errorf("Protected(%q) = %v, want %v", path, got, want)
		}
	}
}
