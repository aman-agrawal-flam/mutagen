package synchronization

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mutagen-io/mutagen/pkg/url"
)

// rm-pg branch gate.
//
// A session labeled rmpg-gate=<name> has a local alpha that feeds one of
// several remotes, each following its own git checkout of that same folder.
// It may only synchronize while every repository listed in
// <alpha>/.rmpg/<name>.heads (one "<relative repo path>\t<HEAD content>" line
// per repository) has exactly the recorded HEAD and no git operation holds
// index.lock or HEAD.lock. The gate is checked before each scan (no scan at
// all while closed) and again after it (a checkout during the scan discards
// the scan). A checkout during staging needs no check here: staged content is
// stored under its computed digest, so a file that changed after the scan
// never matches what the scan expects and is not applied.
//
// The gate fails closed: a missing or malformed record blocks synchronization.

const (
	// rmpgGateLabel is the session label that enables the gate.
	rmpgGateLabel = "rmpg-gate"
	// rmpgGateWaitDuration is how often a closed gate is re-checked.
	rmpgGateWaitDuration = time.Second
)

// rmpgGitDirectory resolves the git directory of the repository rooted at
// repo, following a ".git" file ("gitdir: <path>") as used by submodules and
// worktrees.
func rmpgGitDirectory(repo string) (string, error) {
	dotGit := filepath.Join(repo, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		return "", err
	} else if info.IsDir() {
		return dotGit, nil
	}
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return "", err
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		return "", fmt.Errorf("%s: not a gitdir file", dotGit)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(repo, target)
	}
	return target, nil
}

// rmpgDescribeHead turns HEAD content into a branch name or a short commit.
func rmpgDescribeHead(head string) string {
	if branch, ok := strings.CutPrefix(head, "ref: refs/heads/"); ok {
		return branch
	} else if len(head) > 12 {
		return "detached " + head[:12]
	}
	return head
}

// rmpgGate returns nil when the session may synchronize now, together with a
// token that changes whenever any listed repository's HEAD or reflog changes
// (so a checkout that starts and finishes within one scan is still caught).
// Sessions without the gate label always pass with an empty token.
func (c *controller) rmpgGate() (string, error) {
	name, ok := c.session.Labels[rmpgGateLabel]
	if !ok {
		return "", nil
	}
	if c.session.Alpha.Protocol != url.Protocol_Local {
		return "", errors.New("rmpg gate: alpha is not a local folder")
	}
	root := c.session.Alpha.Path
	record := filepath.Join(root, ".rmpg", name+".heads")
	data, err := os.ReadFile(record)
	if err != nil {
		return "", fmt.Errorf("rmpg gate: unable to read %s: %w", record, err)
	}
	var token strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		rel, want, found := strings.Cut(line, "\t")
		if !found || rel == "" || want == "" {
			return "", fmt.Errorf("rmpg gate: malformed line in %s: %q", record, line)
		}
		gitDirectory, err := rmpgGitDirectory(filepath.Join(root, rel))
		if err != nil {
			return "", fmt.Errorf("rmpg gate: %s: %w", rel, err)
		}
		for _, lock := range []string{"index.lock", "HEAD.lock"} {
			if _, err := os.Lstat(filepath.Join(gitDirectory, lock)); err == nil {
				return "", fmt.Errorf("waiting: git operation in progress in %s", rel)
			}
		}
		head, err := os.ReadFile(filepath.Join(gitDirectory, "HEAD"))
		if err != nil {
			return "", fmt.Errorf("rmpg gate: %s: %w", rel, err)
		}
		got := strings.TrimSpace(string(head))
		if got != want {
			return "", fmt.Errorf("waiting: %s is on %s, this session follows %s",
				rel, rmpgDescribeHead(got), rmpgDescribeHead(want))
		}
		// The reflog grows on every checkout, commit, reset and pull.
		var reflog int64 = -1
		if info, err := os.Stat(filepath.Join(gitDirectory, "logs", "HEAD")); err == nil {
			reflog = info.Size()
		}
		fmt.Fprintf(&token, "%s\t%s\t%d\n", rel, got, reflog)
	}
	return token.String(), nil
}
