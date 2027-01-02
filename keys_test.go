package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	ss "github.com/hashicorp/terraform-plugin-framework/statestore"
	"github.com/zalando/go-keyring"
)

func TestLocalAndCIIdentity(t *testing.T) {
	keyring.MockInit()
	defer keyring.MockRestore()
	repository(t)
	t.Chdir(t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	clearIdentityEnv(t)
	runCommand(t, ".", "git", "init", "-q")
	if _, err := currentIdentity(t.Context()); err == nil {
		t.Fatal("read an identity without a configured Git account")
	}
	if _, err := initIdentity(t.Context()); err == nil {
		t.Fatal("created an identity without a configured Git account")
	}
	runCommand(t, ".", "git", "config", "user.email", "alice@example.invalid")
	if _, err := currentIdentity(t.Context()); err == nil {
		t.Fatal("unexpected local identity")
	}
	var pub bytes.Buffer
	if err := manage(t.Context(), []string{"key", "init"}, &pub); err != nil {
		t.Fatal(err)
	}
	if _, err := age.ParseHybridRecipient(strings.TrimSpace(pub.String())); err != nil {
		t.Fatal("expected only a public recipient")
	}
	if err := manage(t.Context(), []string{"key", "init"}, io.Discard); err == nil {
		t.Fatal("replaced an existing key")
	}
	var again bytes.Buffer
	if err := manage(t.Context(), []string{"key", "public"}, &again); err != nil || again.String() != pub.String() {
		t.Fatal("local key was not preserved")
	}
	runCommand(t, ".", "git", "config", "user.email", "bob@example.invalid")
	if _, err := currentIdentity(t.Context()); err == nil {
		t.Fatal("key belongs to another account")
	}
	runCommand(t, ".", "git", "config", "user.email", "alice@example.invalid")
	for _, raw := range []string{"", "invalid-secret"} {
		t.Setenv(keyEnv, raw)
		if _, err := currentIdentity(t.Context()); err == nil || strings.Contains(err.Error(), "invalid-secret") {
			t.Fatal("invalid CI secret must fail closed")
		}
	}
	ci := identity(t)
	t.Setenv(keyEnv, ci.String())
	again.Reset()
	if err := manage(t.Context(), []string{"key", "public"}, &again); err != nil || again.String() != recipients(ci) {
		t.Fatal("expected the CI recipient")
	}
	if err := manage(t.Context(), []string{"key", "init"}, io.Discard); err == nil {
		t.Fatal("attempted to enroll CI in the local keyring")
	}
	if err := os.Unsetenv(keyEnv); err != nil {
		t.Fatal(err)
	}
	if err := keyring.Set(identityService, "alice@example.invalid", "not-a-valid-identity"); err != nil {
		t.Fatal(err)
	}
	if _, err := currentIdentity(t.Context()); err == nil || strings.Contains(err.Error(), "not-a-valid-identity") {
		t.Fatal("corrupt stored key must fail without exposing it")
	}
	keyring.MockInitWithError(errors.New("keyring-diagnostic"))
	if _, err := currentIdentity(t.Context()); err == nil || strings.Contains(err.Error(), "keyring-diagnostic") {
		t.Fatal("key lookup must not expose keyring diagnostics")
	}
	if _, err := initIdentity(t.Context()); err == nil || strings.Contains(err.Error(), "keyring-diagnostic") {
		t.Fatal("unavailable keyring must fail without exposing raw diagnostics")
	}
}

func TestRecipients(t *testing.T) {
	alice, bob := identity(t), identity(t)
	for _, invalid := range []string{"", "# empty\n", recipients(bob), recipients(alice, alice), recipients(alice) + bob.String(), recipients(alice) + "ssh-ed25519 invalid"} {
		if _, err := parseKeys([]byte(invalid), alice); err == nil || strings.Contains(err.Error(), bob.String()) {
			t.Fatal("invalid recipient list accepted or leaked")
		}
	}
	a, err := parseKeys([]byte("# Team\n"+recipients(bob, alice)), alice)
	if err != nil {
		t.Fatal(err)
	}
	b, err := parseKeys([]byte(recipients(alice, bob)), bob)
	if err != nil || !bytes.Equal(a.manifest, b.manifest) {
		t.Fatal("comments and order changed membership")
	}
}

func TestManageRecipients(t *testing.T) {
	dir := repository(t)
	wd := t.TempDir()
	t.Chdir(wd)
	runCommand(t, wd, "git", "init", "-q")
	runCommand(t, wd, "git", "remote", "add", "states", testURL)
	const name = "state/team"
	alice, bob, ci := identity(t), identity(t), identity(t)
	t.Setenv(keyEnv, alice.String())
	t.Setenv("TF_GIT_TEST_IDENTITY", "unused-identity")
	target := store(alice, name, bob)
	// Decryption alone must never authorize a change without current membership.
	const payload = "existing snapshot\n"
	encrypted, err := target.client.encrypt([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wd, stateFile), string(encrypted), 0600)
	publish := func(file, message string) {
		t.Helper()
		runCommand(t, wd, "git", "add", file)
		runCommand(t, wd, "git", "commit", "-qm", message)
		runCommand(t, wd, "git", "push", dir, "HEAD:refs/heads/"+name)
	}
	publish(stateFile, "snapshot missing recipients")
	head := func() string { return runCommand(t, dir, "git", "rev-parse", name) }
	ciphertext := func() []byte {
		got, err := git(t.Context(), dir, nil, "show", name+":"+stateFile)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	rekey := func(expect string, wantErr bool) {
		t.Helper()
		before := head()
		var out bytes.Buffer
		err := manage(t.Context(), []string{"rekey", "-branch", name, "-remote", "states", "-expect", expect}, &out)
		if (err != nil) != wantErr {
			t.Fatalf("rekey error: %v", err)
		}
		if wantErr {
			if before != head() || out.Len() != 0 {
				t.Fatal("failed operation published a change")
			}
		} else if head() == before || strings.TrimSpace(out.String()) != head() {
			t.Fatal("missing new tip")
		}
	}
	rejectLock := func(s *branchStore) {
		t.Helper()
		before := head()
		var r ss.LockResponse
		s.Lock(t.Context(), ss.LockRequest{StateID: "default"}, &r)
		check(t, r.Diagnostics, true)
		if head() != before {
			t.Fatal("unexpected state change")
		}
	}
	writeFile(t, recipientsFile, string(target.client.manifest), 0600)
	rejectLock(target)
	rekey(head(), true)
	writeFile(t, recipientsFile, recipients(bob), 0600)
	publish(recipientsFile, "operator can decrypt but is not on the list")
	writeFile(t, recipientsFile, string(target.client.manifest), 0600)
	rekey(head(), true)
	publish(recipientsFile, "complete snapshot")
	read(t, target, payload)
	read(t, store(bob, name, alice), payload)
	old := head()
	id := acquire(t, target)
	writeFile(t, recipientsFile, recipients(alice, ci), 0600)
	rekey(head(), true)
	release(t, target, id, false)
	rekey(old, true)
	before := ciphertext()
	rekey(head(), false)
	rekey(head(), true)
	rejectLock(target) // Alice still has access but this checkout has stale membership.
	rejectLock(store(bob, name, alice))
	current := store(ci, name, alice)
	read(t, current, payload)
	if _, err := decrypt(ciphertext(), bob); err == nil {
		t.Fatal("removed member can decrypt new snapshot")
	}
	if data, err := decrypt(before, bob); err != nil || string(data) != payload {
		t.Fatal("old snapshot was not readable by prior member")
	}
	id = acquire(t, current)
	update(t, current, "CI wrote this", false)
	release(t, current, id, false)
	read(t, store(alice, name, ci), "CI wrote this")
	if _, err := decrypt(ciphertext(), bob); err == nil {
		t.Fatal("removed member regained access")
	}
}
