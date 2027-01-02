package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	ss "github.com/hashicorp/terraform-plugin-framework/statestore"
)

const testURL = "fixture:state.git"

func runCommand(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, data)
	}
	return strings.TrimSpace(string(data))
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func testBareRepository(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.invalid")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.invalid")
	runCommand(t, dir, "git", "init", "--bare", "--quiet")
	runCommand(t, dir, "git", "config", "receive.denyNonFastForwards", "true")
	return dir
}

// Exercise the real Git client, upload-pack and receive-pack without
// requiring accounts, a network listener, or the user's SSH credentials.
func repository(t *testing.T) string {
	t.Helper()
	dir := testBareRepository(t)
	script := filepath.Join(t.TempDir(), "transport")
	writeFile(t, script, `#!/bin/sh
set -eu
test -z "${TF_GIT_AGE_IDENTITY-}"
test -z "${TF_GIT_PREVIOUS_AGE_IDENTITY-}"
test -z "${AWS_SECRET_ACCESS_KEY-}${AWS_SESSION_TOKEN-}${AWS_ACCESS_KEY_ID-}"
test "$1" = fixture
case "$2" in
  "git-upload-pack 'state.git'") exec git-upload-pack "$TEST_REMOTE" ;;
  "git-receive-pack 'state.git'") exec git-receive-pack "$TEST_REMOTE" ;;
  *) exit 1 ;;
esac
`, 0700)
	// Git for Windows invokes its bundled shell with slash-separated paths.
	t.Setenv("GIT_SSH_COMMAND", `sh "`+filepath.ToSlash(script)+`"`)
	t.Setenv("GIT_SSH_VARIANT", "simple")
	t.Setenv("TEST_REMOTE", filepath.ToSlash(dir))
	return dir
}

func identity(t *testing.T) *age.HybridIdentity {
	t.Helper()
	k, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return k
}
func recipients(ids ...*age.HybridIdentity) string {
	var lines strings.Builder
	for _, id := range ids {
		lines.WriteString(id.Recipient().String() + "\n")
	}
	return lines.String()
}

func store(key *age.HybridIdentity, name string, others ...*age.HybridIdentity) *branchStore {
	k, err := parseKeys([]byte(recipients(key)+recipients(others...)), key)
	if err != nil {
		panic(err)
	}
	return &branchStore{client: &client{branch: branch{url: testURL, ref: "refs/heads/" + name}, keys: k}}
}
func plainStore(name string) *branchStore {
	return &branchStore{client: &client{branch: branch{url: testURL, ref: "refs/heads/" + name, plaintext: true}}}
}

func check(t *testing.T, ds diag.Diagnostics, expectedError bool) {
	t.Helper()
	if ds.HasError() != expectedError {
		t.Fatalf("expected error=%v, got %v", expectedError, ds)
	}
}

func acquire(t *testing.T, s *branchStore) string {
	t.Helper()
	// Some recovery tests deliberately abandon the original owner.
	if s.tempRoot == "" {
		s.tempRoot = t.TempDir()
	}
	var r ss.LockResponse
	s.Lock(t.Context(), ss.LockRequest{StateID: "default", Operation: "apply"}, &r)
	check(t, r.Diagnostics, false)
	if r.LockID == "" {
		t.Fatal("empty lock ID")
	}
	return r.LockID
}
func release(t *testing.T, s *branchStore, id string, wantErr bool) {
	t.Helper()
	var r ss.UnlockResponse
	s.Unlock(t.Context(), ss.UnlockRequest{StateID: "default", LockID: id}, &r)
	check(t, r.Diagnostics, wantErr)
}
func update(t *testing.T, s *branchStore, value string, wantErr bool) {
	t.Helper()
	var r ss.WriteResponse
	s.Write(t.Context(), ss.WriteRequest{StateID: "default", StateBytes: []byte(value)}, &r)
	check(t, r.Diagnostics, wantErr)
}
func read(t *testing.T, s *branchStore, want string) {
	t.Helper()
	var r ss.ReadResponse
	s.Read(t.Context(), ss.ReadRequest{StateID: "default"}, &r)
	check(t, r.Diagnostics, false)
	if string(r.StateBytes) != want {
		t.Fatal("unexpected snapshot")
	}
}

func TestIndependentBranchesAndRecovery(t *testing.T) {
	dir := repository(t)
	k := identity(t)
	a, b, other := store(k, "state/a"), store(k, "state/a"), store(k, "state/b")
	read(t, a, "")
	update(t, a, "unlocked", true)
	first := acquire(t, a)
	update(t, a, "first checkpoint", false)
	update(t, a, "", true)
	read(t, b, "first checkpoint")
	update(t, a, "latest checkpoint", false)
	var conflict ss.LockResponse
	b.Lock(t.Context(), ss.LockRequest{StateID: "default"}, &conflict)
	check(t, conflict.Diagnostics, true)
	if !strings.Contains(conflict.Diagnostics[0].Detail(), first) {
		t.Fatal("missing recovery ID")
	}
	second := acquire(t, other)
	update(t, other, "independent", false)
	release(t, other, second, false)
	release(t, b, "wrong-id", true)
	release(t, b, first, false)
	current := acquire(t, b)
	update(t, b, "new owner", false)
	update(t, a, "stale", true)
	release(t, a, first, true)
	release(t, b, current, false)
	checkNoTemporaryRepos(t, b)
	read(t, store(k, "state/a"), "new owner")
	read(t, other, "independent")
	raw := runCommand(t, dir, "git", "show", "state/a:"+stateFile)
	if !strings.HasPrefix(raw, "age-encryption.org/v1") || strings.Contains(raw, "new owner") {
		t.Fatal("expected ciphertext")
	}
	var bad ss.LockResponse
	store(identity(t), "state/a").Lock(t.Context(), ss.LockRequest{StateID: "default"}, &bad)
	check(t, bad.Diagnostics, true)
	read(t, b, "new owner")
	var r ss.ReadResponse
	b.Read(t.Context(), ss.ReadRequest{StateID: "other"}, &r)
	check(t, r.Diagnostics, true)
}

func TestInvalidRefAdvertisements(t *testing.T) {
	const ref = "refs/heads/state/demo"
	oid := strings.Repeat("a", 40)
	row := oid + "\t" + ref + "\n"
	for name, output := range map[string]string{
		"empty success":  "",
		"duplicate":      row + row,
		"conflict":       row + strings.Repeat("b", 40) + "\t" + ref + "\n",
		"no separator":   oid + " " + ref + "\n",
		"truncated":      row + "abcd\t" + ref + "\n",
		"extra field":    oid + "\trefs/heads/team\t/" + ref + "\n",
		"unrelated name": oid + "\trefs/heads/other\n",
	} {
		t.Run(name, func(t *testing.T) {
			if tip, err := advertisedTip([]byte(output), ref); err == nil || tip != "" {
				t.Fatal("invalid response must fail without selecting a commit")
			}
		})
	}
}

func TestExactStateBranch(t *testing.T) {
	for _, mode := range []string{"encrypted", "plaintext"} {
		t.Run(mode, func(t *testing.T) {
			remote := repository(t)
			key := identity(t)
			open := func(name string) *branchStore {
				if mode == "plaintext" {
					return plainStore(name)
				}
				return store(key, name)
			}
			const name = "state/demo"
			const ref = "refs/heads/" + name
			head := func(fullName string) string {
				return runCommand(t, remote, "git", "show-ref", "--verify", "--hash", fullName)
			}
			// Both names match ls-remote's pattern. The first also matches
			// Git's branch shorthand when it resolves a push destination.
			other := open(ref)
			id := acquire(t, other)
			update(t, other, "other state", false)
			release(t, other, id, false)
			otherTip := head("refs/heads/" + ref)
			runCommand(t, remote, "git", "update-ref", "refs/heads/team/"+ref, otherTip)

			s := open(name)
			read(t, s, "")
			s.client.requireExisting = true
			var lock ss.LockResponse
			s.Lock(t.Context(), ss.LockRequest{StateID: "default"}, &lock)
			check(t, lock.Diagnostics, true)
			if lock.LockID != "" || !strings.Contains(lock.Diagnostics[0].Detail(), "required Git state branch") {
				t.Fatal("expected a missing branch")
			}

			s.client.requireExisting = false
			id = acquire(t, s)
			update(t, s, "new state", false)
			read(t, s, "new state")
			release(t, s, id, false)
			read(t, open(name), "new state")
			read(t, other, "other state")
			if head("refs/heads/"+ref) != otherTip || head("refs/heads/team/"+ref) != otherTip {
				t.Fatal("a suffix match moved with the state branch")
			}
		})
	}
}

func TestBranchDisappearsBeforeFetch(t *testing.T) {
	remote := repository(t)
	const ref = "refs/heads/state/demo"
	other := plainStore(ref)
	id := acquire(t, other)
	update(t, other, "different state", false)
	release(t, other, id, false)
	s := plainStore("state/demo")
	id = acquire(t, s)
	release(t, s, id, false)

	// Delete only the exact branch between discovery and fetch. Git can
	// still resolve the request to refs/heads/refs/heads/state/demo.
	wrapGit(t, `if [ "$1" = fetch ]; then
  "$REAL_GIT" -C "$TEST_REMOTE" update-ref -d refs/heads/state/demo
fi`)
	var r ss.ReadResponse
	s.Read(t.Context(), ss.ReadRequest{StateID: "default"}, &r)
	check(t, r.Diagnostics, true)
	if len(r.StateBytes) != 0 {
		t.Fatal("read another branch after the requested branch disappeared")
	}
	if got := runCommand(t, remote, "git", "for-each-ref", "--format=%(refname)"); got != "refs/heads/"+ref {
		t.Fatal("expected only the nested branch to remain")
	}
}

func TestExactBranchLease(t *testing.T) {
	remote := repository(t)
	const ref = "refs/heads/state/demo"
	s := plainStore("state/demo")
	acquire(t, s)
	previous := s.client.heldTip
	update(t, s, "checkpoint", false)
	current := s.client.heldTip
	runCommand(t, remote, "git", "update-ref", "refs/heads/"+ref, current)

	// Move the target back after the client's final read. A plain
	// fast-forward would succeed, and the other branch still has the
	// expected commit. Only the lease on the exact target should count.
	t.Setenv("PREVIOUS_TIP", previous)
	wrapGit(t, `if [ "$1" = push ]; then
  "$REAL_GIT" -C "$TEST_REMOTE" update-ref refs/heads/state/demo "$PREVIOUS_TIP"
fi`)
	update(t, s, "stale write", true)
	for name, want := range map[string]string{ref: previous, "refs/heads/" + ref: current} {
		if got := runCommand(t, remote, "git", "show-ref", "--verify", "--hash", name); got != want {
			t.Fatalf("unexpected update to %s", name)
		}
	}
}

func TestBranchEncryptionMismatch(t *testing.T) {
	dir := repository(t)
	key := identity(t)
	for _, tc := range []struct {
		name         string
		owner, other *branchStore
	}{
		{"encrypted", store(key, "encrypted"), plainStore("encrypted")},
		{"plain", plainStore("plain"), store(key, "plain")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := acquire(t, tc.owner)
			update(t, tc.owner, testState, false)
			head := func() string { return runCommand(t, dir, "git", "rev-parse", tc.name) }
			before := head()
			release(t, tc.other, id, true)
			if before != head() {
				t.Fatal("wrong mode changed a locked branch")
			}
			release(t, tc.owner, id, false)
			before = head()
			var r ss.ReadResponse
			tc.other.Read(t.Context(), ss.ReadRequest{StateID: "default"}, &r)
			check(t, r.Diagnostics, true)
			if len(r.StateBytes) != 0 {
				t.Fatal("wrong mode returned state")
			}
			var lock ss.LockResponse
			tc.other.Lock(t.Context(), ss.LockRequest{StateID: "default"}, &lock)
			check(t, lock.Diagnostics, true)
			if lock.LockID != "" || before != head() {
				t.Fatal("wrong mode changed the branch")
			}
			read(t, tc.owner, testState)
		})
	}
}

func TestCompetingInitialLocks(t *testing.T) {
	k := identity(t)
	encrypted := func() *branchStore { return store(k, "state/race") }
	plaintext := func() *branchStore { return plainStore("state/race") }
	t.Run("encrypted", func(t *testing.T) { compete(t, encrypted, encrypted) })
	t.Run("plaintext", func(t *testing.T) { compete(t, plaintext, plaintext) })
	t.Run("different modes", func(t *testing.T) { compete(t, encrypted, plaintext) })
}

func compete(t *testing.T, first, second func() *branchStore) {
	t.Helper()
	repository(t)
	type attempt struct {
		ss.LockResponse
		owner  *branchStore
		reopen func() *branchStore
	}
	ready := make(chan struct{})
	results := make(chan attempt, 2)
	for _, open := range []func() *branchStore{first, second} {
		go func() {
			<-ready
			r := attempt{owner: open(), reopen: open}
			r.owner.Lock(t.Context(), ss.LockRequest{StateID: "default"}, &r.LockResponse)
			results <- r
		}()
	}
	close(ready)
	x, y := <-results, <-results
	if x.Diagnostics.HasError() == y.Diagnostics.HasError() {
		t.Fatalf("expected one winner: %v and %v", x.Diagnostics, y.Diagnostics)
	}
	if x.Diagnostics.HasError() {
		x, y = y, x
	}
	if x.LockID == "" || y.LockID != "" {
		t.Fatal("only the winner should receive a lock ID")
	}
	release(t, x.reopen(), x.LockID, false)
	release(t, x.owner, x.LockID, true)
	read(t, x.reopen(), "")
}

func TestRefuseUnrelatedOrDamagedBranch(t *testing.T) {
	s := store(identity(t), "state/bad")
	manifest := string(s.client.manifest)
	encrypted, err := s.client.encrypt([]byte("valid snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("encrypted", func(t *testing.T) {
		rejectSnapshots(t, s, []map[string]string{
			{recipientsFile: manifest, "README": "project source"},
			{recipientsFile: manifest, stateFile: ""},
			{recipientsFile: manifest, stateFile: "corrupt state"},
			{recipientsFile: manifest, stateFile: string(encrypted), lockFile: "{}"},
			{recipientsFile: manifest, stateFile: string(encrypted), lockFile: "invalid JSON"},
		})
	})
	t.Run("plaintext", func(t *testing.T) {
		rejectSnapshots(t, plainStore("state/bad"), []map[string]string{
			{plainStateFile: ""},
			{emptyStateFile: "corrupt"},
			{emptyStateFile: emptyMarker, plainStateFile: testState},
			{recipientsFile: "unexpected", plainStateFile: testState},
			{stateFile: "unexpected", plainStateFile: testState},
			{plainStateFile: testState, lockFile: "{}"},
		})
	})
}

func rejectSnapshots(t *testing.T, s *branchStore, snapshots []map[string]string) {
	t.Helper()
	dir := repository(t)
	wd := t.TempDir()
	runCommand(t, wd, "git", "init", "-q")
	for i, files := range snapshots {
		for name, value := range files {
			writeFile(t, filepath.Join(wd, name), value, 0600)
		}
		runCommand(t, wd, "git", "add", "-A")
		runCommand(t, wd, "git", "commit", "-qm", "fixture")
		runCommand(t, wd, "git", "push", dir, "HEAD:"+s.client.ref)
		var r ss.LockResponse
		s.Lock(t.Context(), ss.LockRequest{StateID: "default"}, &r)
		check(t, r.Diagnostics, true)
		var read ss.ReadResponse
		s.Read(t.Context(), ss.ReadRequest{StateID: "default"}, &read)
		check(t, read.Diagnostics, true)
		if len(read.StateBytes) != 0 {
			t.Fatalf("returned state from invalid snapshot %d", i)
		}
		if runCommand(t, dir, "git", "rev-parse", s.client.ref) != runCommand(t, wd, "git", "rev-parse", "HEAD") {
			t.Fatalf("changed the branch with invalid snapshot %d", i)
		}
		for name := range files {
			if err := os.Remove(filepath.Join(wd, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestRejectTruncatedSnapshot(t *testing.T) {
	c := store(identity(t), "state/truncated").client
	encrypted, err := c.encrypt(bytes.Repeat([]byte("a"), 100000))
	if err != nil {
		t.Fatal(err)
	}
	if data, err := decrypt(encrypted[:len(encrypted)-1], c.key); err == nil || data != nil {
		t.Fatal("released partial plaintext")
	}
}

func TestRemoteSelection(t *testing.T) {
	repository(t)
	wd := t.TempDir()
	t.Chdir(wd)
	runCommand(t, wd, "git", "init", "-q")
	runCommand(t, wd, "git", "remote", "add", "state", testURL)
	target, err := resolve(t.Context(), "state", "state/network")
	if err != nil || target.url != testURL {
		t.Fatalf("unable to select named remote: %v", err)
	}
	for _, invalid := range []string{"", "-f", "../main", "state/demo.lock", "feature:main"} {
		if _, err := resolve(t.Context(), "state", invalid); err == nil {
			t.Fatalf("accepted invalid branch %q", invalid)
		}
	}
	runCommand(t, wd, "git", "remote", "set-url", "--push", "state", "fixture:other.git")
	if _, err := resolve(t.Context(), "state", "state/a"); err == nil {
		t.Fatal("accepted different push and fetch targets")
	}
	runCommand(t, wd, "git", "remote", "add", "origin", "https://example.invalid/state.git")
	if _, err := resolve(t.Context(), "origin", "state/a"); err == nil {
		t.Fatal("accepted non-SSH transport")
	}
}

func TestReadFailureIsNotAnEmptyBranch(t *testing.T) {
	repository(t)
	t.Setenv("TEST_REMOTE", filepath.Join(t.TempDir(), "missing.git"))
	s := store(identity(t), "state/a")
	var r ss.ReadResponse
	s.Read(t.Context(), ss.ReadRequest{StateID: "default"}, &r)
	check(t, r.Diagnostics, true)
}

func checkNoTemporaryRepos(t *testing.T, s *branchStore) {
	t.Helper()
	if entries, err := os.ReadDir(s.tempRoot); err != nil || len(entries) != 0 {
		t.Fatalf("expected no temporary state repositories, got %d entries, error %v", len(entries), err)
	}
}

func TestLockedReadRequiresCurrentTip(t *testing.T) {
	for _, reason := range []string{"deleted", "same lock, new commit", "force unlock", "offline", "canceled"} {
		t.Run(reason, func(t *testing.T) {
			remote := repository(t)
			s := plainStore("state/demo")
			id := acquire(t, s)
			update(t, s, "checkpoint", false)
			ctx := t.Context()
			ref := s.client.ref
			switch reason {
			case "deleted":
				runCommand(t, remote, "git", "update-ref", "-d", ref)
			case "same lock, new commit":
				next := runCommand(t, remote, "git", "commit-tree", ref+"^{tree}", "-p", ref, "-m", "external change")
				runCommand(t, remote, "git", "update-ref", ref, next)
			case "force unlock":
				release(t, plainStore("state/demo"), id, false)
			case "offline":
				t.Setenv("TEST_REMOTE", filepath.Join(t.TempDir(), "missing.git"))
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			var r ss.ReadResponse
			s.Read(ctx, ss.ReadRequest{StateID: "default"}, &r)
			check(t, r.Diagnostics, true)
			if len(r.StateBytes) != 0 {
				t.Fatal("returned a stale snapshot")
			}
			checkNoTemporaryRepos(t, s)
			t.Setenv("TEST_REMOTE", remote)
			// After discarding local objects, the same owner may still
			// release an unchanged lock. A moved tip remains off limits.
			release(t, s, id, reason != "offline" && reason != "canceled")
			checkNoTemporaryRepos(t, s)
		})
	}
}

func wrapGit(t *testing.T, script string) {
	t.Helper()
	executable, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("REAL_GIT", executable)
	writeFile(t, filepath.Join(dir, "git"), `#!/bin/sh
set -eu
`+script+`
exec "$REAL_GIT" "$@"
`, 0700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A transport error may arrive after receive-pack has updated the branch.
// Lose the response to an actual push, then exercise both readback outcomes.
func TestLostPushAcknowledgement(t *testing.T) {
	remote := repository(t)
	key := identity(t)
	s := store(key, "state/recovery")
	id := acquire(t, s)
	runCommand(t, remote, "git", "update-ref", "refs/heads/team/"+s.client.ref, s.client.heldTip)
	t.Setenv("PUSH_LOG", filepath.Join(t.TempDir(), "pushes"))
	wrapGit(t, `if [ "$1" = push ]; then
  "$REAL_GIT" "$@"
  echo pushed >> "$PUSH_LOG"
  exit 1
fi
if [ "$1" = ls-remote ] && [ -e "$PUSH_LOG" ] && [ "${OFFLINE-}" = yes ]; then
  exit 1
fi`)
	update(t, s, "confirmed", false)
	read(t, s, "confirmed")
	log := os.Getenv("PUSH_LOG")
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OFFLINE", "yes")
	var response ss.WriteResponse
	s.Write(t.Context(), ss.WriteRequest{StateID: "default", StateBytes: []byte("unconfirmed")}, &response)
	check(t, response.Diagnostics, true)
	checkNoTemporaryRepos(t, s)
	tip := runCommand(t, remote, "git", "rev-parse", "state/recovery")
	if !strings.Contains(response.Diagnostics[0].Detail(), tip) {
		t.Fatal("the operator needs the exact unconfirmed commit to check recovery")
	}
	pushes, err := os.ReadFile(log)
	if err != nil || string(pushes) != "pushed\n" {
		t.Fatal("unexpected push count during disconnect")
	}
	t.Setenv("OFFLINE", "no")
	recovered := store(key, "state/recovery")
	read(t, recovered, "unconfirmed")
	release(t, recovered, id, false)
}
