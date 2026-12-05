// Command windshift-triage prepares and pushes runner checkouts.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"windshift/internal/repoprep"
)

func main() {
	if len(os.Args) < 2 {
		fail("usage: windshift-triage <prepare|push> [flags]")
	}
	var err error
	switch os.Args[1] {
	case "prepare":
		err = runPrepare(os.Args[2:])
	case "push":
		err = runPush(os.Args[2:])
	default:
		fail(fmt.Sprintf("unknown subcommand %q (want prepare|push)", os.Args[1]))
	}
	if err != nil {
		fail(err.Error())
	}
}

func runPrepare(args []string) error {
	fs := flag.NewFlagSet("prepare", flag.ExitOnError)
	root := fs.String("root", "", "cache root directory (absolute)")
	wsID := fs.Int("workspace-id", 0, "workspace id")
	repo := fs.String("repo", "", "repo slug owner/name")
	remoteURL := fs.String("remote-url", "", "tokenless remote URL")
	baseRef := fs.String("base-ref", "main", "base ref to branch from")
	continueBranch := fs.String("continue-branch", "", "existing PR head branch to continue (overrides base-ref; pushes back to it)")
	reviewHead := fs.String("review-head", "", "exact PR head commit to check out (review-only)")
	reviewBase := fs.String("review-base", "", "exact PR base commit for the reviewed diff (review-only)")
	var reviewFetchRefs stringListFlag
	fs.Var(&reviewFetchRefs, "review-fetch-ref", "ref fetched before the exact review commit; repeatable (review-only)")
	readOnly := fs.Bool("read-only", false, "checkout is review-only; no branch is eligible for push")
	destDir := fs.String("dest-dir", "", "place the checkout here instead of the default per-run location (WI-449 multi-repo sibling layout)")
	runID := fs.Int("run-id", 0, "run id")
	tokenFile := fs.String("token-file", "", "file holding the SCM token (askpass)")
	transport := fs.String("git-transport", "askpass", "askpass|proxy")
	allowFileURL := fs.Bool("allow-file-url", false, "permit file:// remotes (tests only)")
	_ = fs.Parse(args)

	if err := requireTransport(*transport); err != nil {
		return err
	}
	token, err := readToken(*tokenFile)
	if err != nil {
		return err
	}

	prep, err := repoprep.New(repoprep.Options{RootDir: *root, AllowFileURL: *allowFileURL})
	if err != nil {
		return err
	}
	if *readOnly && *continueBranch != "" {
		return fmt.Errorf("--read-only cannot be combined with --continue-branch")
	}
	pr, err := prep.Prepare(context.Background(), repoprep.RepoSpec{
		WorkspaceID:     *wsID,
		RepoSlug:        *repo,
		RemoteURL:       *remoteURL,
		BaseRef:         *baseRef,
		ContinueBranch:  *continueBranch,
		ReviewHeadSHA:   *reviewHead,
		ReviewBaseSHA:   *reviewBase,
		ReviewFetchRefs: reviewFetchRefs,
		DestDir:         *destDir,
		Token:           token,
	}, *runID)
	if err != nil {
		return err
	}
	if err := chownCheckoutForAgent(pr.Path); err != nil {
		return fmt.Errorf("chown checkout for agent uid: %w", err)
	}
	if *destDir != "" {
		if err := chownDirForAgent(filepath.Dir(*destDir)); err != nil {
			return fmt.Errorf("chown workspace parent for agent uid: %w", err)
		}
	}
	return emit(map[string]string{
		"checkout_path": pr.Path,
		"branch":        pr.Branch,
		"base_commit":   pr.BaseCommit,
	})
}

func chownDirForAgent(dir string) error {
	const agentUID, agentGID = 1000, 1000
	if err := os.Lchown(dir, agentUID, agentGID); err != nil {
		if errors.Is(err, iofs.ErrPermission) {
			fmt.Fprintf(os.Stderr, "windshift-triage: skipping workspace-parent chown (not root): %v\n", err)
			return nil
		}
		return err
	}
	return nil
}

func chownCheckoutForAgent(checkout string) error {
	const agentUID, agentGID = 1000, 1000
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.Lchown(".", agentUID, agentGID); err != nil {
		if errors.Is(err, iofs.ErrPermission) {
			if verr := verifyCheckoutReadable(checkout, agentUID, agentGID); verr != nil {
				return verr
			}
			fmt.Fprintf(os.Stderr, "windshift-triage: skipping checkout chown (not root): %v\n", err)
			return nil
		}
		return err
	}
	return iofs.WalkDir(root.FS(), ".", func(p string, _ iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		return root.Lchown(p, agentUID, agentGID)
	})
}

func verifyCheckoutReadable(checkout string, uid, gid int) error {
	info, err := os.Stat(checkout)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	mode := info.Mode().Perm()
	switch {
	case int(st.Uid) == uid && mode&0o500 == 0o500:
		return nil
	case int(st.Gid) == gid && mode&0o050 == 0o050:
		return nil
	case mode&0o005 == 0o005:
		return nil
	}
	return fmt.Errorf("checkout %s (uid %d gid %d mode %#o) is unreadable by the agent uid %d and this non-root runner cannot chown it — run the runner as root or relax its umask", checkout, st.Uid, st.Gid, mode, uid)
}

func runPush(args []string) error {
	fs := flag.NewFlagSet("push", flag.ExitOnError)
	dest := fs.String("dest", "", "per-run checkout directory")
	branch := fs.String("branch", "", "run branch to push")
	tokenFile := fs.String("token-file", "", "file holding the SCM token (askpass)")
	transport := fs.String("git-transport", "askpass", "askpass|proxy")
	proxyURL := fs.String("proxy-url", "", "git-proxy URL (proxy transport)")
	remoteURL := fs.String("remote-url", "", "trusted push URL (askpass transport)")
	allowFileURL := fs.Bool("allow-file-url", false, "permit file:// remotes (tests only)")
	skipIfHead := fs.String("skip-if-head", "", "base SHA: skip the push when the branch head still equals it (commit-less run)")
	_ = fs.Parse(args)

	if err := requireTransport(*transport); err != nil {
		return err
	}
	token, err := readToken(*tokenFile)
	if err != nil {
		return err
	}

	remoteOverride := *remoteURL
	if *transport == "proxy" {
		if *proxyURL == "" {
			return fmt.Errorf("--proxy-url is required for --git-transport=proxy")
		}
		remoteOverride = *proxyURL
	}
	if remoteOverride == "" {
		return fmt.Errorf("--remote-url is required for --git-transport=askpass")
	}

	head, err := repoprep.PushBranch(context.Background(), repoprep.PushOptions{
		Dest:             *dest,
		Branch:           *branch,
		RemoteURL:        remoteOverride,
		Token:            token,
		AllowFileURL:     *allowFileURL,
		SkipIfHeadEquals: *skipIfHead,
	})
	if errors.Is(err, repoprep.ErrNoNewCommits) {
		return emit(map[string]any{"head_sha": "", "skipped": true})
	}
	if err != nil {
		return err
	}
	return emit(map[string]any{"head_sha": head, "skipped": false})
}

type stringListFlag []string

func (f *stringListFlag) String() string { return strings.Join(*f, ",") }

func (f *stringListFlag) Set(value string) error {
	if value == "" {
		return nil
	}
	*f = append(*f, value)
	return nil
}

func requireTransport(t string) error {
	if t != "askpass" && t != "proxy" {
		return fmt.Errorf("--git-transport must be askpass or proxy, got %q", t)
	}
	return nil
}

func readToken(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path) //nolint:gosec // G304: operator/orchestrator-supplied path
	if err != nil {
		return "", fmt.Errorf("read token file: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

func emit(v any) error {
	enc := json.NewEncoder(os.Stdout)
	return enc.Encode(v)
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "windshift-triage:", msg)
	os.Exit(1)
}
