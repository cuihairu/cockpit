package rpc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ============ Stack Git-ification (P2 ① Git-to-deploy) ============
//
// The stacks root directory is wired to a remote as one whole git repository (bare repo / any git remote);
// pull uses fetch + --ff-only fast-forward (no automatic commit, no merging local divergence);
// drift = working-tree changes relative to HEAD (a stack.file.save UI edit is a local change;
// never silently commit on the user's behalf — an extension of the compose-file-first principle).
// Design decisions: docs/guide/stack-deploy-design.md P2 chapter and the decision-log.

var (
	// gitBranchRe branch name constraints: reject leading '-' (prevents being taken as a git option), reject .. (prevents
	// cross-ref paths); git itself also validates branch characters, this is the entry-side minimal defense
	gitBranchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)

	// gitCredLikeRe userinfo credentials in a URL (user:pass@) — erased before any echo,
	// credentials never reach logs/audit/error messages
	gitCredLikeRe = regexp.MustCompile(`(//)[^/@\s]+@`)
)

// gitOutputTimeout wall-clock limit for a single git command; fetch goes over the network so it gets ample headroom
const gitOutputTimeout = 60 * time.Second

// StackGitChange is one working-tree change relative to the repo (porcelain XY code + path)
type StackGitChange struct {
	Code string `json:"code"`
	Path string `json:"path"`
}

// StackGitStatus is the stacks directory's git integration state (not integrated is not an error, it is the norm)
type StackGitStatus struct {
	Enabled bool   `json:"enabled"`
	Reason  string `json:"reason,omitempty"` // git-unavailable / not-a-repo
	Remote  string `json:"remote,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Head    string `json:"head,omitempty"` // local HEAD (short SHA; empty when nothing committed)
	// RemoteHead short SHA of origin/<branch> (empty when never fetched);
	// head != remoteHead and behind>0 → pullable updates exist
	RemoteHead string           `json:"remoteHead,omitempty"`
	Ahead      int              `json:"ahead"`
	Behind     int              `json:"behind"`
	Changes    []StackGitChange `json:"changes,omitempty"` // drift: local changes vs the repo
}

// gitBin returns the git executable (StackConfig.GitBin injectable; nil/empty = system git)
func (p *StackProvider) gitBin() []string {
	if len(p.gitCmd) > 0 {
		return p.gitCmd
	}
	return []string{"git"}
}

// gitAvailable reports whether the git binary is executable
func (p *StackProvider) gitAvailable() bool {
	bin := p.gitBin()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, bin[0], append(bin[1:], "--version")...).Run() == nil
}

// runGit executes one git command in dir, returning the combined stdout+stderr.
// Error text uniformly passes through sanitizeGitSecret (git echoes URLs with credentials verbatim).
func (p *StackProvider) runGit(dir string, args ...string) (string, error) {
	bin := p.gitBin()
	ctx, cancel := context.WithTimeout(context.Background(), gitOutputTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin[0], append(bin[1:], args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return sanitizeGitSecret(string(out)), err
}

// sanitizeGitSecret erases userinfo credentials from the output
func sanitizeGitSecret(s string) string {
	return gitCredLikeRe.ReplaceAllString(s, "$1***@")
}

// isGitRepo reports whether the stacks directory is already a git repo (worktree root or subdirectory both count)
func isGitRepo(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// GitStatus queries the stacks directory's git integration and drift state
func (p *StackProvider) GitStatus() *StackGitStatus {
	st := &StackGitStatus{}
	if !p.gitAvailable() {
		st.Reason = "git-unavailable"
		return st
	}
	if !isGitRepo(p.dir) {
		st.Reason = "not-a-repo"
		return st
	}

	out, err := p.runGit(p.dir, "config", "--get", "remote.origin.url")
	if err == nil {
		st.Remote = sanitizeGitSecret(strings.TrimSpace(out))
	}
	out, err = p.runGit(p.dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err == nil {
		st.Branch = strings.TrimSpace(out)
	}
	if st.Branch == "" || st.Branch == "HEAD" {
		st.Branch = "main"
	}

	// Local HEAD: when unborn (empty repo) rev-parse fails, Head stays empty
	out, err = p.runGit(p.dir, "rev-parse", "--short", "HEAD")
	if err == nil {
		st.Head = strings.TrimSpace(out)
	}

	// origin/<branch>: only exists after a fetch
	remoteRef := "refs/remotes/origin/" + st.Branch
	out, err = p.runGit(p.dir, "rev-parse", "--short", remoteRef)
	if err == nil {
		st.RemoteHead = strings.TrimSpace(out)
	}
	if st.Head != "" && st.RemoteHead != "" {
		out, err = p.runGit(p.dir, "rev-list", "--left-right", "--count", "HEAD..."+remoteRef)
		if err == nil {
			fmt.Sscanf(strings.TrimSpace(out), "%d\t%d", &st.Ahead, &st.Behind)
		}
	}

	st.Changes = p.gitDriftChanges()
	st.Enabled = true
	return st
}

// gitDriftChanges lists working-tree changes relative to HEAD (porcelain v1, one "XY path" per line).
// Filtered: .cockpit/ reserved directory (deploy logs and other machine products, never part of drift), .git/.
// Rename lines take the new path after ->.
func (p *StackProvider) gitDriftChanges() []StackGitChange {
	// porcelain -uall: untracked expanded file by file (drift hints precise to the file, not the directory)
	out, err := p.runGit(p.dir, "status", "--porcelain", "-uall")
	if err != nil {
		return nil
	}
	changes := make([]StackGitChange, 0, 8)
	for _, line := range strings.Split(out, "\n") {
		if len(line) < 4 {
			continue
		}
		code := strings.TrimSpace(line[:2])
		path := strings.TrimSpace(line[3:])
		if idx := strings.LastIndex(path, " -> "); idx >= 0 {
			path = path[idx+4:]
		}
		path = strings.Trim(path, `"`)
		if path == "" {
			continue
		}
		if gitPathSkipped(path) {
			continue
		}
		changes = append(changes, StackGitChange{Code: code, Path: path})
	}
	if len(changes) == 0 {
		return nil
	}
	return changes
}

// gitPathSkipped drift filter rule: any path segment equal to .cockpit / .git skips the path
func gitPathSkipped(path string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(path), "/") {
		if seg == stackReservedDir || seg == ".git" {
			return true
		}
	}
	return false
}

// validateGitRemote minimal remote-address validation: reject git transport helper syntax (ext:: etc. can
// execute arbitrary commands), reject leading '-' (prevents being taken as a git option), reject control characters.
// Allowed: local paths / file: / http(s): / ssh: / git: / scp syntax (user@host:path).
func validateGitRemote(remote string) error {
	if remote == "" {
		return fmt.Errorf("remote required")
	}
	if strings.Contains(remote, "::") {
		return fmt.Errorf("remote transport helpers (::) not allowed")
	}
	if strings.HasPrefix(remote, "-") {
		return fmt.Errorf("remote must not start with '-'")
	}
	for _, r := range remote {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("remote contains control characters")
		}
	}
	return nil
}

// GitPull pulls the stacks repository from the remote.
//
// First integration (directory not yet a repo): init → remote add → fetch → checkout -B
// to origin/<branch> (requires the remote branch to already exist — push a first version elsewhere for an empty repo).
// Already integrated: after fetch, fast-forward with --ff-only (explicit error on local commit divergence, never deciding
// rebase/merge on the user's behalf; when working-tree tracked files are modified git refuses the merge, and the raw error
// contains the conflicting file list, which is exactly the material for the drift hint).
func (p *StackProvider) GitPull(params map[string]interface{}) (map[string]interface{}, error) {
	remote := paramString(params, "remote")
	branch := paramString(params, "branch")
	if branch == "" {
		branch = "main"
	}
	if !gitBranchRe.MatchString(branch) || strings.Contains(branch, "..") {
		return nil, fmt.Errorf("invalid branch name: %q", branch)
	}
	if !p.gitAvailable() {
		return nil, fmt.Errorf("git unavailable on agent host")
	}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create stacks dir: %w", err)
	}

	if !isGitRepo(p.dir) {
		if err := validateGitRemote(remote); err != nil {
			return nil, err
		}
		return p.gitAttach(remote, branch)
	}
	if remote != "" {
		if err := validateGitRemote(remote); err != nil {
			return nil, err
		}
		if _, err := p.runGit(p.dir, "remote", "set-url", "origin", remote); err != nil {
			// origin does not exist yet (init was run but no remote was ever configured)
			if _, err2 := p.runGit(p.dir, "remote", "add", "origin", remote); err2 != nil {
				return nil, fmt.Errorf("set remote: %s", err2)
			}
		}
	}

	if _, err := p.runGit(p.dir, "fetch", "origin", "--prune"); err != nil {
		return nil, fmt.Errorf("fetch: %s", err)
	}

	// Target branch: switch when explicitly specified (git refuses on dirty-tree conflicts), otherwise use the current branch
	out, err := p.runGit(p.dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("read branch: %s", err)
	}
	current := strings.TrimSpace(out)
	if current != branch {
		if _, err := p.runGit(p.dir, "checkout", branch); err != nil {
			return nil, fmt.Errorf("checkout %s: %s", branch, err)
		}
	}

	remoteRef := "refs/remotes/origin/" + branch
	if _, err := p.runGit(p.dir, "rev-parse", "--verify", "--quiet", remoteRef); err != nil {
		return nil, fmt.Errorf("remote branch %s not found (empty repository? push a commit first)", branch)
	}
	if _, err := p.runGit(p.dir, "merge", "--ff-only", remoteRef); err != nil {
		// Local changes / local commit divergence — git's rejection reason is precisely the drift hint for the user
		return nil, fmt.Errorf("merge conflict, resolve local changes first: %s", err)
	}

	st := p.GitStatus()
	return map[string]interface{}{
		"enabled":    st.Enabled,
		"remote":     st.Remote,
		"branch":     st.Branch,
		"head":       st.Head,
		"remoteHead": st.RemoteHead,
		"ahead":      st.Ahead,
		"behind":     st.Behind,
		"changes":    st.Changes,
	}, nil
}

// gitAttach first integration: init + remote + fetch + checkout to land the remote content
func (p *StackProvider) gitAttach(remote, branch string) (map[string]interface{}, error) {
	if _, err := p.runGit(p.dir, "init"); err != nil {
		return nil, fmt.Errorf("git init: %s", err)
	}
	// Point HEAD at the target branch explicitly (git init -b needs 2.28+, symbolic-ref works on all versions)
	if _, err := p.runGit(p.dir, "symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
		return nil, fmt.Errorf("set branch %s: %s", branch, err)
	}
	if _, err := p.runGit(p.dir, "remote", "add", "origin", remote); err != nil {
		return nil, fmt.Errorf("remote add: %s", err)
	}
	if _, err := p.runGit(p.dir, "fetch", "origin", "--prune"); err != nil {
		return nil, fmt.Errorf("fetch: %s", err)
	}
	remoteRef := "refs/remotes/origin/" + branch
	if _, err := p.runGit(p.dir, "rev-parse", "--verify", "--quiet", remoteRef); err != nil {
		return nil, fmt.Errorf("remote branch %s not found (empty repository? push a commit first)", branch)
	}
	// -B: equivalent to checkout under an unborn HEAD; if remote files clash with existing local stacks, git refuses
	// to overwrite untracked files and reports the conflict list (no silent overwriting of local files)
	if _, err := p.runGit(p.dir, "checkout", "-B", branch, remoteRef); err != nil {
		return nil, fmt.Errorf("checkout: %s", err)
	}
	st := p.GitStatus()
	return map[string]interface{}{
		"enabled":    st.Enabled,
		"remote":     st.Remote,
		"branch":     st.Branch,
		"head":       st.Head,
		"remoteHead": st.RemoteHead,
		"ahead":      st.Ahead,
		"behind":     st.Behind,
		"changes":    st.Changes,
	}, nil
}

// GitDeploy webhook-triggered deploy (P2 ②): after the git pull, decide which stacks to redeploy based on
// "the files changed by this pull" — when HEAD advances, diff old→new and take the top-level directory name (i.e. the
// stack name); on first integration (no HEAD before) deploy all stacks in the repo; when HEAD didn't move (only local
// drift or no updates) nothing is deployed. up is an async task (a busy stack is recorded as skipped without erroring).
func (p *StackProvider) GitDeploy(params map[string]interface{}) (map[string]interface{}, error) {
	oldHead := p.gitHeadShort()
	pullRes, err := p.GitPull(params)
	if err != nil {
		return nil, err
	}
	newHead, _ := pullRes["head"].(string)

	var names []string
	switch {
	case oldHead == "":
		// First integration: deploy all stacks currently in the repo
		if entries, err := os.ReadDir(p.dir); err == nil {
			for _, e := range entries {
				if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
					names = append(names, e.Name())
				}
			}
		}
	case oldHead != "" && newHead != "" && oldHead != newHead:
		// HEAD advanced: top-level directories changed by this pull (i.e. stack names)
		if out, err := p.runGit(p.dir, "diff", "--name-only", oldHead, newHead); err == nil {
			for _, line := range strings.Split(out, "\n") {
				line = strings.TrimSpace(line)
				if i := strings.Index(line, "/"); i > 0 {
					line = line[:i]
				}
				if line != "" {
					names = append(names, line)
				}
			}
		}
	}

	deployed := []map[string]interface{}{}
	skipped := []map[string]interface{}{}
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		// Non-stack directories (no compose file / invalid name) are skipped silently — the repo may contain
		// README, scripts and other non-stack content
		if !stackNameRe.MatchString(name) {
			continue
		}
		if findComposeFile(filepath.Join(p.dir, name)) == "" {
			continue
		}
		res, err := p.UpStack(name)
		if err != nil {
			skipped = append(skipped, map[string]interface{}{"stack": name, "reason": sanitizeGitSecret(err.Error())})
			continue
		}
		deployed = append(deployed, map[string]interface{}{"stack": name, "taskId": res["taskId"]})
	}

	pullRes["deployed"] = deployed
	pullRes["skipped"] = skipped
	return pullRes, nil
}

// gitHeadShort current HEAD short SHA (returns "" when not integrated / nothing committed)
func (p *StackProvider) gitHeadShort() string {
	if !isGitRepo(p.dir) {
		return ""
	}
	out, err := p.runGit(p.dir, "rev-parse", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}
