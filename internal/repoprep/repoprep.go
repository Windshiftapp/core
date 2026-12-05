// Package repoprep prepares isolated per-run clones and pushes their branches.
package repoprep

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"windshift/internal/redact"
)

// RepoSpec identifies a cache-scoped repository and its tokenless remote.
type RepoSpec struct {
	WorkspaceID int
	RepoSlug    string // "owner/name" — must not contain ".." or be absolute
	RemoteURL   string
	BaseRef     string // default "main"
	Token       string
	// ContinueBranch names the existing PR head for a continuation.
	ContinueBranch string
	// ReviewHeadSHA / ReviewBaseSHA pin a review-only checkout to the exact
	// PR revisions the action observed. ReviewFetchRefs are best-effort refs
	// (head branch, provider PR refs) fetched first so a fork PR or a provider
	// that rejects a direct SHA want still resolves from local history. Review
	// mode never creates a pushable run branch.
	ReviewHeadSHA   string
	ReviewBaseSHA   string
	ReviewFetchRefs []string
	// DestDir overrides the checkout path, not the cache path.
	DestDir string
}

// Prepared identifies a runner-side checkout and the base it was cut from.
type Prepared struct {
	Path       string
	Branch     string
	BaseCommit string
	RemoteURL  string

	cacheDir string
	repoKey  string
}

// Preparer manages bare caches and per-run checkouts.
type Preparer struct {
	rootDir      string
	gitBinary    string
	logger       *log.Logger
	allowFileURL bool

	mu        sync.Mutex
	repoLocks map[string]*sync.Mutex
}

// Options controls construction. RootDir (absolute, writable) is required.
type Options struct {
	RootDir   string
	GitBinary string
	Logger    *log.Logger
	// AllowFileURL permits local Git remotes for tests.
	AllowFileURL bool
}

// New constructs a Preparer without touching disk.
func New(opts Options) (*Preparer, error) {
	if opts.RootDir == "" {
		return nil, errors.New("repoprep: RootDir is required")
	}
	if !filepath.IsAbs(opts.RootDir) {
		return nil, fmt.Errorf("repoprep: RootDir must be absolute, got %q", opts.RootDir)
	}
	gitBin := opts.GitBinary
	if gitBin == "" {
		gitBin = "git"
	}
	logger := opts.Logger
	if logger == nil {
		logger = log.Default()
	}
	return &Preparer{
		rootDir:      opts.RootDir,
		gitBinary:    gitBin,
		logger:       logger,
		allowFileURL: opts.AllowFileURL,
		repoLocks:    make(map[string]*sync.Mutex),
	}, nil
}

func (p *Preparer) lockFor(key string) *sync.Mutex {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l, ok := p.repoLocks[key]; ok {
		return l
	}
	l := &sync.Mutex{}
	p.repoLocks[key] = l
	return l
}

func validateBranch(branch string) error {
	if branch == "" {
		return errors.New("branch is required")
	}
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("branch must not start with '-', got %q", branch)
	}
	if strings.ContainsAny(branch, " \t\n\r:?*[\\~^") {
		return fmt.Errorf("branch contains invalid characters, got %q", branch)
	}
	return nil
}

func validateRepoSlug(slug string) error {
	if slug == "" {
		return errors.New("repo slug is required")
	}
	if filepath.IsAbs(slug) {
		return fmt.Errorf("repo slug must be relative, got %q", slug)
	}
	clean := filepath.Clean(slug)
	if clean != slug || strings.Contains(slug, "..") {
		return fmt.Errorf("repo slug must not contain .. or trailing slashes, got %q", slug)
	}
	return nil
}

// Prepare makes a self-contained checkout for one run.
func (p *Preparer) Prepare(ctx context.Context, spec RepoSpec, runID int) (*Prepared, error) {
	if spec.WorkspaceID == 0 {
		return nil, errors.New("repoprep: WorkspaceID is required")
	}
	if err := validateRepoSlug(spec.RepoSlug); err != nil {
		return nil, fmt.Errorf("repoprep: %w", err)
	}
	if spec.RemoteURL == "" {
		return nil, errors.New("repoprep: RemoteURL is required")
	}
	review := spec.ReviewHeadSHA != ""
	if review && spec.ContinueBranch != "" {
		return nil, errors.New("repoprep: a review checkout cannot continue a push branch")
	}
	continuation := spec.ContinueBranch != ""
	baseRef := spec.BaseRef
	if baseRef == "" {
		baseRef = "main"
	}
	fetchRef := baseRef
	if continuation {
		if err := validateBranch(spec.ContinueBranch); err != nil {
			return nil, fmt.Errorf("repoprep: continue branch: %w", err)
		}
		fetchRef = spec.ContinueBranch
	}
	if review {
		if err := validateCommitSHA(spec.ReviewHeadSHA); err != nil {
			return nil, fmt.Errorf("repoprep: review head: %w", err)
		}
		if err := validateCommitSHA(spec.ReviewBaseSHA); err != nil {
			return nil, fmt.Errorf("repoprep: review base: %w", err)
		}
	}

	repoKey := fmt.Sprintf("%d:%s", spec.WorkspaceID, spec.RepoSlug)
	repoLock := p.lockFor(repoKey)
	repoLock.Lock()
	defer repoLock.Unlock()

	repoRoot := filepath.Join(p.rootDir, fmt.Sprintf("%d", spec.WorkspaceID), spec.RepoSlug)
	cacheDir := filepath.Join(repoRoot, ".bare")
	if err := p.ensureBare(ctx, cacheDir, spec.RemoteURL, spec.Token); err != nil {
		return nil, fmt.Errorf("ensure bare cache: %w", err)
	}
	if review {
		// Try each advertised ref best-effort; a fork PR's branch is not in the
		// target repository, and some providers reject a direct SHA want.
		for _, ref := range spec.ReviewFetchRefs {
			if err := validateBranch(ref); err != nil {
				p.logger.Printf("repoprep: skip invalid review fetch ref %q: %v", ref, err)
				continue
			}
			if err := p.fetchRef(ctx, cacheDir, ref, spec.Token); err != nil {
				p.logger.Printf("repoprep: review fetch ref %s unavailable: %v", ref, err)
			}
		}
		if err := p.fetchCommit(ctx, cacheDir, spec.ReviewBaseSHA, spec.Token); err != nil {
			return nil, fmt.Errorf("fetch reviewed base %s: %w", spec.ReviewBaseSHA, err)
		}
		if err := p.fetchCommit(ctx, cacheDir, spec.ReviewHeadSHA, spec.Token); err != nil {
			return nil, fmt.Errorf("fetch reviewed head %s: %w", spec.ReviewHeadSHA, err)
		}
	} else if err := p.fetchRef(ctx, cacheDir, fetchRef, spec.Token); err != nil {
		return nil, fmt.Errorf("fetch %s: %w", fetchRef, err)
	}
	baseCommitRef := fetchRef
	if review {
		baseCommitRef = spec.ReviewHeadSHA
	}
	baseCommit, err := p.revParse(ctx, cacheDir, baseCommitRef)
	if err != nil {
		return nil, fmt.Errorf("rev-parse %s: %w", baseCommitRef, err)
	}

	dest := filepath.Join(repoRoot, "runs", fmt.Sprintf("%d", runID))
	if spec.DestDir != "" {
		dest = spec.DestDir
	}
	branch := fmt.Sprintf("agent-runs/run-%d", runID)
	if continuation {
		branch = spec.ContinueBranch
	}
	if review {
		branch = fmt.Sprintf("agent-review/run-%d", runID)
	}

	if err := os.RemoveAll(dest); err != nil {
		return nil, fmt.Errorf("clear stale checkout: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		return nil, fmt.Errorf("mkdir runs dir: %w", err)
	}

	if err := p.runGitLocalSource(ctx, "", "clone", "--no-hardlinks", cacheDir, dest); err != nil {
		return nil, fmt.Errorf("clone cache -> checkout: %w", err)
	}
	if err := p.runGit(ctx, dest, "checkout", "-B", branch, baseCommit); err != nil {
		return nil, fmt.Errorf("checkout run branch: %w", err)
	}
	if err := p.runGit(ctx, dest, "remote", "set-url", "origin", spec.RemoteURL); err != nil {
		return nil, fmt.Errorf("reset origin url: %w", err)
	}

	return &Prepared{
		Path:       dest,
		Branch:     branch,
		BaseCommit: baseCommit,
		RemoteURL:  spec.RemoteURL,
		cacheDir:   cacheDir,
		repoKey:    repoKey,
	}, nil
}

// Push delivers only the run branch to its real remote through PushBranch.
func (p *Preparer) Push(ctx context.Context, pr *Prepared, token string) error {
	if pr == nil {
		return errors.New("repoprep: nil prepared checkout")
	}
	_, err := PushBranch(ctx, PushOptions{
		Dest:             pr.Path,
		Branch:           pr.Branch,
		RemoteURL:        pr.RemoteURL,
		Token:            token,
		GitBinary:        p.gitBinary,
		AllowFileURL:     p.allowFileURL,
		SkipIfHeadEquals: pr.BaseCommit,
		TempRoot:         p.tempRoot(),
	})
	return err
}

// ErrNoNewCommits means the branch still points at the supplied base commit.
var ErrNoNewCommits = errors.New("repoprep: branch head equals base — no new commits to push")

// PushOptions configures delivery of a single branch from an existing checkout.
type PushOptions struct {
	Dest         string
	Branch       string
	RemoteURL    string
	Token        string
	GitBinary    string
	AllowFileURL bool
	// SkipIfHeadEquals optionally supplies the base SHA for ErrNoNewCommits.
	SkipIfHeadEquals string
	// TempRoot prefers an executable location over the system temp directory.
	TempRoot string
}

// PushBranch sends one branch to the required caller-supplied RemoteURL and
// returns its delivered head SHA.
func PushBranch(ctx context.Context, opts PushOptions) (string, error) {
	if opts.Dest == "" || opts.Branch == "" {
		return "", errors.New("repoprep: Dest and Branch are required")
	}
	if opts.RemoteURL == "" {
		return "", errors.New("repoprep: RemoteURL is required for sanitized push")
	}
	gitBin := opts.GitBinary
	if gitBin == "" {
		gitBin = "git"
	}
	destAbs, err := filepath.Abs(opts.Dest)
	if err != nil {
		return "", fmt.Errorf("abs dest: %w", err)
	}
	safeCfgDir, err := mkdirTempPreferring(opts.TempRoot, "windshift-safedir-*")
	if err != nil {
		return "", fmt.Errorf("temp safe.directory config: %w", err)
	}
	defer func() { _ = os.RemoveAll(safeCfgDir) }()
	safeCfgPath := filepath.Join(safeCfgDir, "gitconfig")
	safeCfg := fmt.Sprintf("[safe]\n\tdirectory = %s\n\tdirectory = %s\n", destAbs, filepath.Join(destAbs, ".git"))
	if err := os.WriteFile(safeCfgPath, []byte(safeCfg), 0o600); err != nil {
		return "", fmt.Errorf("write safe.directory config: %w", err)
	}
	safeEnv := []string{"GIT_CONFIG_GLOBAL=" + safeCfgPath}

	shaOut, err := gitOutputEnv(ctx, gitBin, opts.AllowFileURL, destAbs, safeEnv, "rev-parse", "refs/heads/"+opts.Branch+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("rev-parse %s: %w", opts.Branch, err)
	}
	sha := strings.TrimSpace(shaOut)
	if opts.SkipIfHeadEquals != "" && sha == opts.SkipIfHeadEquals {
		return "", ErrNoNewCommits
	}

	tmp, err := mkdirTempPreferring(opts.TempRoot, "windshift-sanitized-push-*")
	if err != nil {
		return "", fmt.Errorf("temp push repo: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if _, err := gitOutputEnv(ctx, gitBin, opts.AllowFileURL, tmp, nil, "init", "."); err != nil {
		return "", fmt.Errorf("init sanitized push repo: %w", err)
	}
	fetchSpec := fmt.Sprintf("+refs/heads/%s:refs/heads/%s", opts.Branch, opts.Branch)
	if _, err := gitOutputEnv(ctx, gitBin, true, tmp, safeEnv, "fetch", "--no-tags", "--no-recurse-submodules", destAbs, fetchSpec); err != nil {
		return "", fmt.Errorf("fetch branch into sanitized push repo: %w", err)
	}
	fetchedOut, err := gitOutputEnv(ctx, gitBin, opts.AllowFileURL, tmp, nil, "rev-parse", "refs/heads/"+opts.Branch+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("rev-parse sanitized %s: %w", opts.Branch, err)
	}
	if fetched := strings.TrimSpace(fetchedOut); fetched != sha {
		return "", fmt.Errorf("sanitized push repo fetched %s, expected %s", fetched, sha)
	}

	refspec := fmt.Sprintf("%s:refs/heads/%s", sha, opts.Branch)
	if err := gitWithToken(ctx, gitBin, opts.AllowFileURL, tmp, opts.Token, opts.TempRoot, "push", opts.RemoteURL, refspec); err != nil {
		return "", fmt.Errorf("push %s: %w", opts.Branch, err)
	}
	return sha, nil
}

// Cleanup removes a checkout, logging failures without returning them.
func (p *Preparer) Cleanup(_ context.Context, pr *Prepared) error {
	if pr == nil {
		return nil
	}
	repoLock := p.lockFor(pr.repoKey)
	repoLock.Lock()
	defer repoLock.Unlock()
	if err := os.RemoveAll(pr.Path); err != nil {
		p.logger.Printf("repoprep: cleanup %s: %v", pr.Path, err)
	}
	return nil
}

// RunWorkspaceDir returns the common parent for multi-repo checkouts.
func (p *Preparer) RunWorkspaceDir(runID int) string {
	return filepath.Join(p.rootDir, ".workspaces", fmt.Sprintf("run-%d", runID))
}

// CleanupWorkspaceDir removes a multi-repo workspace on a best-effort basis.
func (p *Preparer) CleanupWorkspaceDir(runID int) {
	dir := p.RunWorkspaceDir(runID)
	if err := os.RemoveAll(dir); err != nil {
		p.logger.Printf("repoprep: cleanup workspace %s: %v", dir, err)
	}
}

// EvictIdle returns the number of old caches removed. It checks for checkouts
// in each cache's own runs directory.
func (p *Preparer) EvictIdle(maxAge time.Duration, now time.Time) (int, error) {
	if p.rootDir == "" {
		return 0, nil
	}
	type bareEntry struct{ repoRoot, repoKey, barePath string }
	var found []bareEntry
	walkErr := filepath.WalkDir(p.rootDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil //nolint:nilerr // skip unreadable entries and keep walking
		}
		if !d.IsDir() || d.Name() != ".bare" {
			return nil
		}
		repoRoot := filepath.Dir(path)
		rel, rerr := filepath.Rel(p.rootDir, repoRoot)
		if rerr != nil {
			return fs.SkipDir
		}
		parts := strings.SplitN(rel, string(filepath.Separator), 2)
		if len(parts) == 2 {
			found = append(found, bareEntry{repoRoot: repoRoot, repoKey: parts[0] + ":" + parts[1], barePath: path})
		}
		return fs.SkipDir
	})

	evicted := 0
	for _, e := range found {
		lock := p.lockFor(e.repoKey)
		lock.Lock()
		if entries, _ := os.ReadDir(filepath.Join(e.repoRoot, "runs")); len(entries) == 0 {
			info, serr := os.Stat(filepath.Join(e.barePath, "FETCH_HEAD"))
			if serr != nil {
				info, serr = os.Stat(e.barePath)
			}
			if serr == nil && now.Sub(info.ModTime()) > maxAge {
				if rmErr := os.RemoveAll(e.repoRoot); rmErr != nil {
					p.logger.Printf("repoprep: evict %s: %v", e.repoRoot, rmErr)
				} else {
					evicted++
				}
			}
		}
		lock.Unlock()
	}
	return evicted, walkErr
}

func (p *Preparer) ensureBare(ctx context.Context, cacheDir, remoteURL, token string) error {
	if _, err := os.Stat(filepath.Join(cacheDir, "HEAD")); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(cacheDir), 0o750); err != nil {
		return fmt.Errorf("mkdir parent: %w", err)
	}
	if err := p.runGitWithToken(ctx, "", token, "clone", "--bare", remoteURL, cacheDir); err != nil {
		return fmt.Errorf("git clone --bare: %w", err)
	}
	if err := p.runGit(ctx, cacheDir, "config", "gc.auto", "0"); err != nil {
		return fmt.Errorf("config gc.auto 0: %w", err)
	}
	return nil
}

func (p *Preparer) fetchRef(ctx context.Context, cacheDir, ref, token string) error {
	spec := fmt.Sprintf("+%s:%s", ref, ref)
	return p.runGitWithToken(ctx, cacheDir, token, "fetch", "--prune", "origin", spec)
}

// fetchCommit makes one exact commit object available without moving any ref,
// so a review can check out the revision the action observed even after the
// PR branch has advanced.
func (p *Preparer) fetchCommit(ctx context.Context, cacheDir, sha, token string) error {
	if err := validateCommitSHA(sha); err != nil {
		return err
	}
	if p.hasCommit(ctx, cacheDir, sha) {
		return nil
	}
	return p.runGitWithToken(ctx, cacheDir, token, "fetch", "--no-tags", "origin", sha)
}

func (p *Preparer) hasCommit(ctx context.Context, dir, sha string) bool {
	_, err := p.runGitOutput(ctx, dir, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

func validateCommitSHA(sha string) error {
	if len(sha) != 40 && len(sha) != 64 {
		return fmt.Errorf("commit must be a full 40- or 64-character object id, got %q", sha)
	}
	for i := 0; i < len(sha); i++ {
		switch c := sha[i]; {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return fmt.Errorf("commit must be hexadecimal, got %q", sha)
		}
	}
	return nil
}

func (p *Preparer) revParse(ctx context.Context, dir, ref string) (string, error) {
	out, err := p.runGitOutput(ctx, dir, "rev-parse", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (p *Preparer) runGit(ctx context.Context, dir string, args ...string) error {
	_, err := gitOutputEnv(ctx, p.gitBinary, p.allowFileURL, dir, nil, args...)
	return err
}

func (p *Preparer) runGitLocalSource(ctx context.Context, dir string, args ...string) error {
	_, err := gitOutputEnv(ctx, p.gitBinary, true, dir, nil, args...)
	return err
}

func (p *Preparer) runGitWithToken(ctx context.Context, dir, token string, args ...string) error {
	return gitWithToken(ctx, p.gitBinary, p.allowFileURL, dir, token, p.tempRoot(), args...)
}

func (p *Preparer) tempRoot() string {
	return filepath.Join(p.rootDir, ".tmp")
}

func (p *Preparer) runGitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	return gitOutputEnv(ctx, p.gitBinary, p.allowFileURL, dir, nil, args...)
}

func gitWithToken(ctx context.Context, gitBinary string, allowFileURL bool, dir, token, tempRoot string, args ...string) error {
	if token == "" {
		_, err := gitOutputEnv(ctx, gitBinary, allowFileURL, dir, nil, args...)
		return err
	}
	dirPath, askpassPath, err := writeAskpassHelper(tempRoot)
	if err != nil {
		return fmt.Errorf("setup askpass: %w", err)
	}
	defer func() { _ = os.RemoveAll(dirPath) }()
	_, err = gitOutputEnv(ctx, gitBinary, allowFileURL, dir, []string{
		"GIT_ASKPASS=" + askpassPath,
		"AGENT_GIT_TOKEN=" + token,
	}, args...)
	return err
}

func gitOutputEnv(ctx context.Context, gitBinary string, allowFileURL bool, dir string, extraEnv []string, args ...string) (string, error) {
	fileAllow := "never"
	allowedProtocols := "https"
	if allowFileURL {
		fileAllow = "always"
		allowedProtocols = "https:file"
	}
	prefixed := append([]string{
		"-c", "protocol.ext.allow=never",
		"-c", "protocol.file.allow=" + fileAllow,
		"-c", "protocol.tar.allow=never",
		"-c", "core.hooksPath=/dev/null",
		"-c", "credential.helper=",
		"-c", "core.fsmonitor=",
	}, args...)
	cmd := exec.CommandContext(ctx, gitBinary, prefixed...) //nolint:gosec // G204: Git binary is operator-configured; arguments are passed directly to Git.
	if dir != "" {
		cmd.Dir = dir
	}
	globalConfig := "/dev/null"
	for _, e := range extraEnv {
		if v, ok := strings.CutPrefix(e, "GIT_CONFIG_GLOBAL="); ok {
			globalConfig = v
		}
	}
	env := make([]string, 0, len(cmd.Environ())+4+len(extraEnv))
	for _, e := range cmd.Environ() {
		if strings.HasPrefix(e, "GIT_CONFIG_GLOBAL=") {
			continue
		}
		env = append(env, e)
	}
	env = append(env,
		"GIT_ALLOW_PROTOCOL="+allowedProtocols,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+globalConfig,
		"GIT_TERMINAL_PROMPT=0",
	)
	cmd.Env = env
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		joined := strings.Join(args, " ")
		return redact.String(string(out)), fmt.Errorf("git %s: %w (out=%q)", joined, err, redact.String(strings.TrimSpace(string(out))))
	}
	return string(out), nil
}

func mkdirTempPreferring(preferredRoot, pattern string) (string, error) {
	if preferredRoot == "" {
		return os.MkdirTemp("", pattern)
	}
	rootErr := os.MkdirAll(preferredRoot, 0o700)
	if rootErr == nil {
		dir, err := os.MkdirTemp(preferredRoot, pattern)
		if err == nil {
			return dir, nil
		}
		rootErr = err
	}
	dir, sysErr := os.MkdirTemp("", pattern)
	if sysErr != nil {
		return "", errors.Join(rootErr, sysErr)
	}
	return dir, nil
}

func writeAskpassHelper(tempRoot string) (dirPath, scriptPath string, err error) {
	dirPath, err = mkdirTempPreferring(tempRoot, "windshift-askpass-*")
	if err != nil {
		return "", "", err
	}
	if err = os.Chmod(dirPath, 0o700); err != nil { //nolint:gosec // G302: dir needs +x to be traversed
		_ = os.RemoveAll(dirPath)
		return "", "", err
	}
	scriptPath = filepath.Join(dirPath, "askpass.sh")
	body := "#!/bin/sh\ncase \"$1\" in\n  Username*) printf 'oauth2\\n' ;;\n  Password*) printf '%s\\n' \"$AGENT_GIT_TOKEN\" ;;\nesac\n"
	if err = os.WriteFile(scriptPath, []byte(body), 0o700); err != nil { //nolint:gosec // G306: GIT_ASKPASS needs the exec bit
		_ = os.RemoveAll(dirPath)
		return "", "", err
	}
	return dirPath, scriptPath, nil
}
