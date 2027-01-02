package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

const (
	stateFile      = "terraform.tfstate.age"
	plainStateFile = "terraform.tfstate"
	emptyStateFile = "terraform.tfstate.empty"
	emptyMarker    = "empty\n"
	lockFile       = "terraform.tflock"
	recipientsFile = ".age-recipients"
)

// Resolve the checkout's remote once. All object operations run in a disposable
// bare repository, so a provider operation never checks out the state branch
// or stages files from the user's working tree.
type branch struct {
	url, ref  string
	plaintext bool
}

func branchRef(ctx context.Context, name string) (string, error) {
	if name == "" || strings.HasPrefix(name, "-") {
		return "", errors.New("provide a valid state branch name")
	}
	// Stripping a pasted ref could silently redirect an existing nested branch.
	if strings.HasPrefix(name, "refs/") {
		return "", errors.New("use a short branch name such as state/demo. Names starting with refs/ are not allowed. Verify the intended state branch before changing an existing configuration")
	}
	ref := "refs/heads/" + name
	if _, err := git(ctx, "", nil, "check-ref-format", ref); err != nil {
		return "", errors.New("cannot validate the state branch name with git check-ref-format")
	}
	return ref, nil
}

func validateRemoteName(remote string) error {
	if remote == "" || strings.HasPrefix(remote, "-") {
		return errors.New("specify a non-empty Git remote name that does not start with a dash")
	}
	return nil
}

func resolve(ctx context.Context, remote, name string) (branch, error) {
	ref, err := branchRef(ctx, name)
	if err != nil {
		return branch{}, err
	}
	b := branch{ref: ref}
	if err := validateRemoteName(remote); err != nil {
		return b, err
	}
	for _, args := range [][]string{{"remote", "get-url", "--all", remote}, {"remote", "get-url", "--push", "--all", remote}} {
		out, err := git(ctx, "", nil, args...)
		if err != nil {
			return b, errors.New("cannot resolve the Git remote in this checkout")
		}
		url := strings.TrimSuffix(string(out), "\n")
		if url == "" || strings.ContainsAny(url, "\r\n") || strings.HasPrefix(url, "-") || (b.url != "" && url != b.url) {
			return b, errors.New("configure a single identical fetch and push URL for the state remote")
		}
		// Keep credentials in HTTPS URLs out of subsequent Git command lines.
		// Accept SSH URLs and Git's scp-like form. Git enforces the protocol
		// again after applying any URL rewrite rules.
		host, path, hasColon := strings.Cut(url, ":")
		if !strings.HasPrefix(url, "ssh://") && (!hasColon || host == "" || path == "" || strings.Contains(host, "/") || strings.Contains(url, "://")) {
			return b, errors.New("the state remote must use SSH")
		}
		b.url = url
	}
	return b, nil
}

// Keep secret material out of Git and its SSH children. Never relay raw stderr
// (including server messages, URLs or command arguments) into Terraform logs.
func git(ctx context.Context, dir string, in []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	for _, s := range os.Environ() {
		k, _, _ := strings.Cut(s, "=")
		// Environment names are case-insensitive on Windows.
		k = strings.ToUpper(k)
		// Keep provider identities out of Git even if a caller exports unused ones.
		if strings.HasPrefix(k, "TF_GIT_") && strings.HasSuffix(k, "_IDENTITY") {
			continue
		}
		switch k {
		case "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_SECURITY_TOKEN", "AWS_CONTAINER_AUTHORIZATION_TOKEN":
			continue
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_ALLOW_PROTOCOL":
			continue
		}
		cmd.Env = append(cmd.Env, s)
	}
	// Reject remote helpers and URL rewrites to transports other than SSH.
	cmd.Env = append(cmd.Env, "GIT_ALLOW_PROTOCOL=ssh")
	cmd.Stdin = bytes.NewReader(in)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s failed: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

func bareRepository(ctx context.Context, parent string) (string, error) {
	dir, err := os.MkdirTemp(parent, "terraform-git-")
	if err != nil {
		return "", errors.New("cannot create Git working directory")
	}
	if _, err := git(ctx, dir, nil, "init", "--bare", "--quiet"); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

type snapshot struct {
	tip        string
	state      []byte
	lock       []byte
	recipients []byte
}

func (b branch) head(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, nil, "ls-remote", "--exit-code", "--refs", b.url, b.ref)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 2 {
			return "", nil
		}
		return "", fmt.Errorf("check the SSH remote and access to the state repository: %w", err)
	}
	return advertisedTip(out, b.ref)
}

// ls-remote matches patterns at any slash boundary, even for a full ref.
// Only the exact name can establish the tip used for reads and push leases.
var remoteRefLine = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})\t(refs/[^[:space:][:cntrl:]]+)$`)

func advertisedTip(out []byte, ref string) (string, error) {
	var tip string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(out), "\n"), "\n") {
		match := remoteRefLine.FindStringSubmatch(line)
		switch {
		case match == nil:
			return "", errors.New("unexpected Git reference advertisement")
		case match[2] == ref:
			if tip != "" {
				return "", errors.New("duplicate Git reference advertisement")
			}
			tip = match[1]
		case !strings.HasSuffix(match[2], "/"+ref):
			return "", errors.New("unexpected Git reference advertisement")
		}
	}
	return tip, nil
}

func (b branch) load(ctx context.Context, dir string) (snapshot, error) {
	var s snapshot
	head, err := b.head(ctx, dir)
	if err != nil || head == "" {
		return s, err
	}
	// Only the tip is needed to read state and create a direct child commit.
	if _, err := git(ctx, dir, nil, "fetch", "--no-tags", "--depth=1", b.url, b.ref); err != nil {
		return s, err
	}
	oid, err := git(ctx, dir, nil, "rev-parse", "FETCH_HEAD")
	if err != nil {
		return s, err
	}
	// If the branch vanished, Git can resolve the same argument as a
	// short name on a different branch. Never read that branch's state.
	if strings.TrimSpace(string(oid)) != head {
		return s, errors.New("Git state branch changed during fetch")
	}
	return b.readSnapshot(ctx, dir, head)
}

func (b branch) readSnapshot(ctx context.Context, dir, tip string) (snapshot, error) {
	s := snapshot{tip: tip}
	entries, err := git(ctx, dir, nil, "ls-tree", "-z", s.tip)
	if err != nil {
		return s, err
	}
	// Select the layout from the caller's configuration, never from remote
	// files. A mode mismatch or a mixed tree must stop before any write.
	var marker []byte
	files := map[string]*[]byte{lockFile: &s.lock}
	if b.plaintext {
		files[plainStateFile] = &s.state
		files[emptyStateFile] = &marker
	} else {
		files[stateFile] = &s.state
		files[recipientsFile] = &s.recipients
	}
	for _, entry := range strings.Split(strings.TrimSuffix(string(entries), "\x00"), "\x00") {
		meta, name, _ := strings.Cut(entry, "\t")
		dest := files[name]
		if !strings.HasPrefix(meta, "100644 blob ") || dest == nil {
			return s, fmt.Errorf("unexpected file on Git state branch, verify the branch and encrypt=%t", !b.plaintext)
		}
		data, err := git(ctx, dir, nil, "cat-file", "blob", s.tip+":"+name)
		if err != nil {
			return s, err
		}
		if len(data) == 0 {
			return s, errors.New("empty file on Git state branch")
		}
		*dest = data
	}
	if marker != nil {
		if string(marker) != emptyMarker || s.state != nil {
			return s, errors.New("invalid or conflicting empty state marker")
		}
	} else if s.state == nil {
		return s, errors.New("state file missing from existing branch")
	}
	if !b.plaintext && s.recipients == nil {
		return s, errors.New("encrypted state branch is missing .age-recipients")
	}
	return s, nil
}

// Each transaction publishes exactly one child of the observed tip. The lease
// must match that tip, or require a nonexistent ref on first creation. Never
// rebase state or retry a write against a different parent.
func (b branch) publish(ctx context.Context, dir string, s snapshot, message string) (string, error) {
	name, data := stateFile, s.state
	if b.plaintext {
		name = plainStateFile
		// An initial plan can lock and unlock before any state is written.
		// Never mistake a truncated or missing file for an intentional empty state.
		if data == nil {
			name, data = emptyStateFile, []byte(emptyMarker)
		}
	}
	var tree bytes.Buffer
	for _, file := range []struct {
		name string
		data []byte
	}{{name, data}, {lockFile, s.lock}, {recipientsFile, s.recipients}} {
		if file.data == nil {
			continue
		}
		hash, err := git(ctx, dir, file.data, "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&tree, "100644 blob %s\t%s\n", bytes.TrimSpace(hash), file.name)
	}
	treeID, err := git(ctx, dir, tree.Bytes(), "mktree")
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", strings.TrimSpace(string(treeID)), "-m", message}
	if s.tip != "" {
		args = append(args, "-p", s.tip)
	}
	id, err := git(ctx, dir, nil, args...)
	if err != nil {
		return "", fmt.Errorf("check Git author and committer configuration: %w", err)
	}
	tip := strings.TrimSpace(string(id))
	// Even a fully qualified explicit push destination can also match a
	// branch whose short name is that ref. Git looks up mapped destinations
	// exactly. In this private repository only the staged tip matches the
	// source pattern, so the wildcard expands to the empty string.
	src := "refs/terraform/" + tip
	if _, err := git(ctx, dir, nil, "update-ref", src, tip); err != nil {
		return "", err
	}
	_, err = git(ctx, dir, nil, "push", "--force-with-lease="+b.ref+":"+s.tip, b.url, src+"*:"+b.ref+"*")
	if err != nil {
		// A lost acknowledgement can follow a successful update. Confirm the exact
		// commit before reporting success. Never repeat a push with an unknown result.
		actual, readErr := b.head(ctx, dir)
		if readErr != nil {
			return "", fmt.Errorf("cannot confirm push of %s to %s, inspect remote before retrying: %w", tip, b.ref, readErr)
		}
		if actual != tip {
			return "", fmt.Errorf("commit %s was not confirmed at %s, check competing writers and permissions: %w", tip, b.ref, err)
		}
	}
	return tip, nil
}
