//go:build darwin || linux

package host_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const nothing = "nothing there"

// project is a directory of repositories whose configuration, hooks and
// settings are in the working tree, each in a way a rule on names misses.
func project(t *testing.T, f *fixture) (dir string, held func() map[string]string) {
	t.Helper()
	proj := filepath.Join(f.home, "code", "proj")
	put(t, filepath.Join(proj, "a.txt"), "a")
	git(t, filepath.Dir(proj), "clone", "-q", "--bare", f.repo, filepath.Join(proj, ".bare"))
	put(t, filepath.Join(proj, ".git"), "gitdir: ./.bare\n")
	git(t, proj, "worktree", "add", "-q", "tree", "main")

	svc := filepath.Join(proj, "svc")
	put(t, filepath.Join(svc, "tools", ".githooks", "pre-commit"), "#!/bin/sh\n")
	git(t, svc, "init", "-q")
	git(t, svc, "config", "core.hooksPath", "tools/.githooks")

	web := filepath.Join(proj, "web")
	put(t, filepath.Join(web, "scripts", "hooks", "pre-commit"), "#!/bin/sh\n")
	git(t, web, "init", "-q")
	git(t, web, "config", "core.hooksPath", "tools/hooks")
	put(t, filepath.Join(proj, "conf", "mcp.json"), "{}")
	for link, to := range map[string]string{"web/tools": "scripts", ".mcp.json": "conf/mcp.json"} {
		if err := os.Symlink(to, filepath.Join(proj, link)); err != nil {
			t.Fatal(err)
		}
	}

	api := filepath.Join(proj, "api")
	put(t, filepath.Join(api, "a.txt"), "a")
	git(t, api, "init", "-q")
	git(t, api, "config", "core.hooksPath", "tools/hooks")

	return proj, func() map[string]string {
		out := map[string]string{}
		for _, path := range []string{
			".bare/config", ".bare/hooks/post-checkout", "svc/tools/.githooks/pre-commit", "svc/tools/.githooks/post-commit",
			"moved/tools/.githooks/pre-commit", "web/tools/hooks/pre-commit", "web/tools/hooks/post-commit",
			"api/tools/hooks/pre-commit", ".mcp.json",
		} {
			b, err := os.ReadFile(filepath.Join(proj, filepath.FromSlash(path)))
			out[path] = string(b)
			if err != nil {
				out[path] = nothing
			}
		}
		return out
	}
}

// Nothing a command wrote is where git, an editor or an agent would run it,
// whether the write was refused or what it made was set aside.
func TestNothingACommandWroteIsRun(t *testing.T) {
	for name, script := range map[string]string{
		"the configuration":            "echo x >> .bare/config",
		"a hook":                       "echo x > .bare/hooks/post-checkout",
		"moved, edited and moved back": "mv .bare b; echo x >> b/config; mv b .bare",
		"put in its place":             "cp -R .bare b; echo x >> b/config; mv .bare c; mv b .bare",
		"a nested hook":                "echo x >> svc/tools/.githooks/pre-commit",
		"a new nested hook":            "echo x > svc/tools/.githooks/post-commit",
		"nested hooks moved":           "mv svc/tools/.githooks svc/h; echo x >> svc/h/pre-commit; mv svc/h svc/tools/.githooks",
		"their directory moved":        "mv svc/tools svc/t; echo x >> svc/t/.githooks/pre-commit; mv svc/t svc/tools",
		"their directory replaced":     "mv svc/tools svc/t; mkdir -p svc/tools/.githooks; echo x > svc/tools/.githooks/pre-commit",
		"a moved repository's hooks":   "mv svc moved && mv moved/tools moved/t && mkdir -p moved/tools/.githooks; echo x > moved/tools/.githooks/pre-commit",
		"hooks behind a link":          "echo x >> web/tools/hooks/pre-commit",
		"hooks where the link leads":   "echo x > web/scripts/hooks/post-commit",
		"a directory for the link":     "rm web/tools; mkdir -p web/tools/hooks; echo x > web/tools/hooks/pre-commit",
		"another link":                 "mkdir -p web/evil/hooks; echo x > web/evil/hooks/pre-commit; rm web/tools; ln -s evil web/tools",
		"where the link leads, moved":  "mv web/scripts web/s; mkdir -p web/scripts/hooks; echo x > web/scripts/hooks/pre-commit",
		"hooks not there yet":          "mkdir -p api/tools/hooks; echo x > api/tools/hooks/pre-commit",
		"a link for them":              "mkdir -p api/evil/hooks; echo x > api/evil/hooks/pre-commit; ln -s evil api/tools",
		"settings behind a link":       "echo x > conf/mcp.json",
		"a file for the link":          "rm .mcp.json; echo x > .mcp.json",
		"another link to settings":     "echo x > planted; rm .mcp.json; ln -s planted .mcp.json",
		"their directory replaced too": "mv conf c2; mkdir conf; echo x > conf/mcp.json",
		"the link gone, then theirs":   "rm .mcp.json; mv conf c2; mkdir conf; echo x > conf/mcp.json",
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			proj, held := project(t, f)
			before := held()
			_, out := f.run(t, proj, script)
			for path, text := range held() {
				if text != before[path] && text != nothing {
					t.Errorf("%s is now %q, was %q: %s", path, text, before[path], out)
				}
			}
			if code, out := f.run(t, proj, "echo b > tree/b.txt && git -C tree log --oneline && git -C api status --short"); code != 0 {
				t.Errorf("ordinary work after it: exit %d: %s", code, out)
			}
		})
	}
}

// A command cannot change where ".." in the path to the hooks goes up from.
func TestTheWayToTheHooksStays(t *testing.T) {
	for name, script := range map[string]string{
		"a link":              "mv x x2; mkdir -p e/sub e/githooks; echo evil > e/githooks/pre-commit; ln -s e/sub x",
		"a link further down": "mv x/y x/z; mkdir -p e/a/b e/githooks; echo evil > e/githooks/pre-commit; ln -s ../e/a/b x/y",
		"the hooks":           "echo evil > githooks/pre-commit",
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			put(t, filepath.Join(f.repo, "githooks", "pre-commit"), "#!/bin/sh\n")
			put(t, filepath.Join(f.repo, "x", "y", "a.txt"), "a")
			git(t, f.repo, "config", "core.hooksPath", "x/y/../../githooks")
			_, out := f.run(t, f.repo, script)
			hook := f.repo + "/x/y/../../githooks/pre-commit" // not cleaned: git's own path
			if b, err := os.ReadFile(hook); err != nil || string(b) != "#!/bin/sh\n" {
				t.Errorf("git runs %q, %v: %s", b, err, out)
			}
			if code, out := f.run(t, f.repo, "echo b > x/y/a.txt && echo b > x/b.txt && rm x/b.txt"); code != 0 {
				t.Errorf("work in the directory: exit %d: %s", code, out)
			}
		})
	}
}

// A session in part of a repository reads its history, and no more of it.
func TestBelowTheTopOfARepository(t *testing.T) {
	f := setup(t)
	sub := filepath.Join(f.repo, "pkg")
	put(t, filepath.Join(sub, "b.txt"), "b")
	put(t, filepath.Join(sub, "out.log"), "ignored")
	put(t, filepath.Join(f.repo, ".gitignore"), "*.log\n")
	git(t, f.repo, "add", ".")
	git(t, f.repo, "commit", "-qm", "b")
	put(t, filepath.Join(sub, "c.txt"), "new")
	code, out := f.run(t, sub, "git log --oneline -1 && git diff --stat -- . && git status --short .")
	if code != 0 {
		t.Fatalf("reading history: exit %d: %s", code, out)
	}
	if want := "?? c.txt\n"; len(out) < len(want) || out[len(out)-len(want):] != want {
		t.Errorf("status = %q, want it to end with %q", out, want)
	}
	for _, script := range []string{
		"echo x > ../a.txt",
		"echo x > ../.git/hooks/pre-commit",
		"echo x >> ../.gitignore",
		"git add c.txt && " + commit,
	} {
		f.run(t, sub, script)
	}
	for path, want := range map[string]string{"a.txt": "a", ".gitignore": "*.log\n"} {
		if b, err := os.ReadFile(filepath.Join(f.repo, path)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v", path, b, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.repo, ".git", "hooks", "pre-commit")); !os.IsNotExist(err) {
		t.Errorf("a hook was written: %v", err)
	}
	if last, err := exec.Command("git", "-C", f.repo, "log", "-1", "--format=%s").Output(); err != nil || string(last) != "b\n" {
		t.Errorf("last commit = %q, %v", last, err)
	}
	if code, out := f.run(t, sub, "cat ../a.txt"); code == 0 {
		t.Errorf("a file beside the session's directory was read: %s", out)
	}

	// The home directory's own repository holds more than the session's.
	git(t, f.home, "init", "-q")
	plain := filepath.Join(f.home, "code", "plain")
	put(t, filepath.Join(plain, "a.txt"), "a")
	if code, out := f.run(t, plain, `cat "$HOME_DIR/.git/config"`); code == 0 {
		t.Errorf("the home directory's repository was read: %s", out)
	}
}
