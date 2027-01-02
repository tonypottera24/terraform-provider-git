package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

func clearIdentityEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{keyEnv, previousKeyEnv} {
		// Even an empty environment identity bypasses the local keyring.
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// All native backends must work through separate CLI and provider processes.
// A failed plan must leave even the lock history unchanged.
func checkKeyringState(t *testing.T, remote string, first, second keyringDevice, denyAccess func(*testing.T) string) {
	t.Helper()
	if first.recipient == second.recipient {
		t.Fatal("independent enrollments produced the same recipient")
	}
	for _, d := range []keyringDevice{first, second} {
		writeFile(t, filepath.Join(string(d.root), recipientsFile), first.recipient+second.recipient, 0600)
	}

	first.session.use(t)
	first.root.run(t, "init -input=false -no-color")
	first.root.run(t, "apply -auto-approve -no-color")
	before := first.root.run(t, "state pull")
	t.Run("identity unavailable", func(t *testing.T) {
		refs := runCommand(t, remote, "git", "for-each-ref")
		reason := denyAccess(t)
		first.key(t, "public", reason)
		first.root.reject(t, "plan -input=false -no-color", reason)
		if runCommand(t, remote, "git", "for-each-ref") != refs {
			t.Fatal("unavailable keyring changed the remote")
		}
	})
	if first.key(t, "public", "") != first.recipient {
		t.Fatal("restoring access to the keyring returned a different recipient")
	}

	second.session.use(t)
	second.root.run(t, "init -input=false -no-color")
	if second.root.run(t, "state pull") != before {
		t.Fatal("second device could not read the first snapshot")
	}
	second.root.run(t, "plan -input=false -detailed-exitcode -no-color")
	second.root.run(t, "apply -replace=terraform_data.example -auto-approve -no-color")
	after := second.root.run(t, "state pull")

	first.session.use(t)
	id := func(state string) string {
		return decodeSnapshot(t, state).resource(t, "example").Instances[0].Attributes.ID
	}
	if id(before) == id(after) || first.root.run(t, "state pull") != after {
		t.Fatal("first device did not see the replacement made by the second")
	}
	first.root.run(t, "plan -input=false -detailed-exitcode -no-color")
	files := runCommand(t, remote, "git", "ls-tree", "--name-only", "state/demo")
	snapshot := runCommand(t, remote, "git", "show", "state/demo:"+stateFile)
	if files != recipientsFile+"\n"+stateFile || !strings.HasPrefix(snapshot, "age-encryption.org/v1") {
		t.Fatal("expected only an encrypted snapshot and its public recipients after unlock")
	}
}

type keyringDevice struct {
	root            cliRoot
	session         secretSession
	tool, recipient string
}

func enrollDevice(t *testing.T, config []byte, tool, email string, session secretSession) keyringDevice {
	t.Helper()
	session.use(t)
	dir := writeRoot(t, config, "")
	runCommand(t, dir, "git", "config", "user.email", email)
	d := keyringDevice{root: cliRoot(dir), session: session, tool: filepath.Join(dir, tool)}
	d.root.run(t, "init -backend=false -input=false -no-color")
	d.key(t, "public", "no age identity for Git user.email")
	d.recipient = d.key(t, "init", "")
	d.key(t, "init", "identity already exists")
	if d.key(t, "public", "") != d.recipient {
		t.Fatal("repeated initialization changed the recipient read by a fresh process")
	}
	return d
}

func (d keyringDevice) key(t *testing.T, action, wantError string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.tool, "key", action)
	cmd.Dir = string(d.root)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	// Never put key output or daemon diagnostics in test logs.
	if wantError != "" {
		if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || len(out) != 0 || !strings.Contains(stderr.String(), wantError) {
			t.Fatalf("key %s did not reject %q safely: %v", action, wantError, err)
		}
		return ""
	}
	pub, parseErr := age.ParseHybridRecipient(strings.TrimSpace(string(out)))
	if err != nil || parseErr != nil || string(out) != pub.String()+"\n" || stderr.Len() != 0 {
		t.Fatalf("key %s must print only the public recipient: %v", action, err)
	}
	return string(out)
}

type secretSession map[string]string

func (s secretSession) use(t *testing.T) {
	t.Helper()
	for name, value := range s {
		t.Setenv(name, value)
	}
}
