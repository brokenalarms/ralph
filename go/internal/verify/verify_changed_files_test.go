package verify

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A project's verify command narrows what it checks by reading CHANGED_FILES,
// one path per line. It must see exactly the list it was given, and nothing at
// all when no list was given, which it reads as "check everything".
func TestRunTests_PassesChangedFilesOnlyWhenGiven(t *testing.T) {
	dir := t.TempDir()
	script := `printf '%s' "${CHANGED_FILES-UNSET}" > seen.txt`
	os.WriteFile(filepath.Join(dir, "verify.sh"), []byte(script), 0o644)
	cmd := "sh verify.sh"
	seen := func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "seen.txt"))
		return string(b)
	}

	RunTests(context.Background(), RunTestsOpts{IdleTimeout: time.Minute, ConfigVerify: cmd, Dirs: []string{dir}, ChangedFiles: []string{"web/a.ts", "Sources/B.swift"}})
	if got := seen(); got != "web/a.ts\nSources/B.swift" {
		t.Errorf("CHANGED_FILES = %q, want the two paths one per line", got)
	}

	RunTests(context.Background(), RunTestsOpts{IdleTimeout: time.Minute, ConfigVerify: cmd, Dirs: []string{dir}})
	if got := seen(); got != "UNSET" {
		t.Errorf("CHANGED_FILES = %q, want it unset when no list is given", got)
	}
}
