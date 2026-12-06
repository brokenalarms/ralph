package git

import (
	"context"
	"errors"
	"strings"
	"testing"
)

var unattendedSSHCheckArgs = []string{
	"-c", "core.sshCommand=ssh -o BatchMode=yes -o IgnoreUnknown=UseKeychain -o UseKeychain=no",
	"ls-remote", "origin", "HEAD",
}

func callIndex(calls []gitCall, prefix ...string) int {
	for i, c := range calls {
		if matchArgs(c.Args, prefix) {
			return i
		}
	}
	return -1
}

func newInitTestRepo(t *testing.T, runner *stubRunner) *repo {
	dir := t.TempDir()
	return newRepoForTest(Config{ProjectDir: dir, WorkDir: dir, RalphDir: dir, BaseBranch: "main", Logger: discardLog{}}, nil, withRunner(runner))
}

// Proves: with an SSH origin, loop startup checks that git can authenticate
// to origin without a prompt or the macOS keychain, before the base-branch
// fetch that would otherwise hang on a passphrase prompt.
func TestInit_SSHOrigin_ChecksUnattendedAuthBeforeFetch(t *testing.T) {
	for _, url := range []string{"git@github.com:owner/repo.git", "ssh://git@github.com/owner/repo.git"} {
		t.Run(url, func(t *testing.T) {
			runner := newStubRunner().On("remote get-url origin", url, nil)
			r := newInitTestRepo(t, runner)

			_ = r.Init(context.Background())

			calls := runner.Called()
			check := callIndex(calls, unattendedSSHCheckArgs...)
			fetch := callIndex(calls, "fetch", "origin", "main")
			if check < 0 {
				t.Fatalf("unattended SSH auth check not run; calls: %v", calls)
			}
			if fetch < 0 || check > fetch {
				t.Fatalf("auth check (index %d) must run before fetch origin main (index %d)", check, fetch)
			}
		})
	}
}

// Proves: when SSH auth to origin only works interactively, the loop refuses
// to start with an error carrying git's stderr and naming ssh-add, without
// fetching or creating a worktree.
func TestInit_SSHOriginAuthFails_RefusesToStart(t *testing.T) {
	runner := newStubRunner().
		On("remote get-url origin", "git@github.com:owner/repo.git", nil).
		On("-c", "", errors.New("exit status 128: git@github.com: Permission denied (publickey)."))
	r := newInitTestRepo(t, runner)

	err := r.Init(context.Background())

	if err == nil {
		t.Fatal("Init succeeded; want unattended SSH auth error")
	}
	if !strings.Contains(err.Error(), "Permission denied (publickey).") {
		t.Errorf("error missing git stderr: %v", err)
	}
	if !strings.Contains(err.Error(), "ssh-add") {
		t.Errorf("error does not name ssh-add as the remedy: %v", err)
	}
	if runner.CalledWith("fetch") || runner.CalledWith("worktree") {
		t.Errorf("Init continued past the failed auth check; calls: %v", runner.Called())
	}
}

// Proves: non-SSH origins (https, local paths) skip the SSH auth check and
// Init proceeds to the base-branch fetch as before.
func TestInit_NonSSHOrigin_SkipsAuthCheck(t *testing.T) {
	for _, url := range []string{"https://github.com/owner/repo.git", "/tmp/origin.git", "file:///tmp/origin.git"} {
		t.Run(url, func(t *testing.T) {
			runner := newStubRunner().On("remote get-url origin", url, nil)
			r := newInitTestRepo(t, runner)

			_ = r.Init(context.Background())

			if runner.CalledWith("-c") || runner.CalledWith("ls-remote") {
				t.Errorf("auth check ran for non-SSH origin %q", url)
			}
			if !runner.CalledWith("fetch", "origin", "main") {
				t.Errorf("Init did not proceed to fetch origin main")
			}
		})
	}
}
