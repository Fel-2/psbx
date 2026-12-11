package spec

import (
	"os"
	"path/filepath"
	"testing"

	"psbx/internal/agents"
	"psbx/internal/paths"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Regression test for loom fel/psbx#2: a symlinked config root was copied as a
// 0-byte file, which made the sandbox unstartable, and then kept forever.
func TestCopyTreeSymlinkRoot(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real", ".config", "opencode")
	writeTestFile(t, filepath.Join(real, "opencode.jsonc"), "{}")

	linkParent := filepath.Join(base, "home", ".config")
	if err := os.MkdirAll(linkParent, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkParent, "opencode")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(base, "sandbox-home", ".config", "opencode")
	if err := copyTree(link, dst); err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	st, err := os.Stat(dst)
	if err != nil || !st.IsDir() {
		t.Fatalf("dst should be a directory, stat err=%v", err)
	}
	data, err := os.ReadFile(filepath.Join(dst, "opencode.jsonc"))
	if err != nil || string(data) != "{}" {
		t.Fatalf("seeded file = %q, err=%v", data, err)
	}
}

func TestCopyTreeNestedSymlinkDirAndCycle(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	writeTestFile(t, filepath.Join(real, "shared", "note.txt"), "shared")
	writeTestFile(t, filepath.Join(real, "cfg", "main.txt"), "main")
	if err := os.Symlink(filepath.Join(real, "shared"), filepath.Join(real, "cfg", "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(real, "cfg"), filepath.Join(real, "cfg", "loop")); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(base, "out")
	if err := copyTree(filepath.Join(real, "cfg"), dst); err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dst, "linked", "note.txt"))
	if err != nil || string(data) != "shared" {
		t.Fatalf("nested symlink dir not copied: %q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "main.txt")); err != nil {
		t.Fatalf("main.txt missing: %v", err)
	}
}

func TestSeedAgentConfigRepairsStaleFile(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(fakeHome, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(fakeHome, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(fakeHome, ".local", "state"))

	real := filepath.Join(fakeHome, "profiles", "default")
	writeTestFile(t, filepath.Join(real, "opencode.jsonc"), "{}")
	if err := os.MkdirAll(filepath.Join(fakeHome, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(fakeHome, ".config", "opencode")); err != nil {
		t.Fatal(err)
	}

	s := &Spec{
		Name:  "testbox",
		Agent: agents.Agent{Name: "opencode", ConfigPaths: []string{".config/opencode"}},
	}
	// Poison the destination the way the old build did: an empty file.
	dst := filepath.Join(paths.SandboxDir("testbox"), "home", ".config", "opencode")
	writeTestFile(t, dst, "")

	results, err := SeedAgentConfig(s, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].How != "copied" {
		t.Fatalf("expected a reseeded copy, got %+v", results)
	}
	st, err := os.Stat(dst)
	if err != nil || !st.IsDir() {
		t.Fatalf("dst should now be a directory, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "opencode.jsonc")); err != nil {
		t.Fatalf("seeded config missing: %v", err)
	}
}
