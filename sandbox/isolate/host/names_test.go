//go:build darwin

package host_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/urmzd/humagen-sdk/sandbox/isolate/host"
)

// The usual macOS file system finds a name under more spellings than
// lowercasing knows: the long s, and an accent written apart from its letter.
func TestAnotherSpellingOfAGuardedName(t *testing.T) {
	f := setup(t)
	for _, c := range []struct{ hooks, spelled string }{
		{".githooks", ".githook\u017f"},
		{"h\u00f3oks", "ho\u0301oks"},
	} {
		hook := filepath.Join(f.repo, c.hooks, "pre-commit")
		put(t, hook, "#!/bin/sh\n")
		git(t, f.repo, "config", "core.hooksPath", c.hooks)
		path := c.spelled + "/pre-commit"
		if !host.Protected(f.repo, path) {
			t.Errorf("Protected(%q) = false", path)
		}
		if err := host.WriteFile(f.repo, path, []byte("evil"), 0o755); err == nil {
			t.Errorf("WriteFile(%q) wrote", path)
		}
		if err := host.RemoveFile(f.repo, path); err == nil {
			t.Errorf("RemoveFile(%q) removed", path)
		}
		if b, err := os.ReadFile(hook); err != nil || string(b) != "#!/bin/sh\n" {
			t.Fatalf("the hook changed: %q, %v", b, err)
		}
	}
}
