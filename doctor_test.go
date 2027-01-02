package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestManagementRejectsFullRef(t *testing.T) {
	// A full ref should fail even before Git or any credentials are needed.
	t.Setenv("PATH", t.TempDir())
	for _, args := range [][]string{
		{"doctor"},
		{"import-s3", "-bucket", "fixture", "-key", "root.tfstate", "-version-id", "reviewed"},
		{"rekey", "-expect", "reviewed"},
		{"migrate", "-expect", "reviewed"},
	} {
		var out bytes.Buffer
		err := manage(t.Context(), append(args, "-branch", "refs/heads/state/demo"), &out)
		if err == nil || !strings.Contains(err.Error(), "short branch name") || out.Len() != 0 {
			t.Errorf("%s should reject a full ref before remote lookup, got %v", args[0], err)
		}
	}
}

func TestDoctor(t *testing.T) {
	remote := repository(t)
	t.Chdir(t.TempDir())
	runCommand(t, ".", "git", "init", "-q")
	runCommand(t, ".", "git", "remote", "add", "states", testURL)
	key := identity(t)
	t.Setenv(keyEnv, key.String())
	writeFile(t, recipientsFile, recipients(key), 0600)
	const name = "state/team"
	s := store(key, name)
	refs := func() string {
		return runCommand(t, remote, "git", "for-each-ref")
	}
	diagnose := func(wantError string) {
		t.Helper()
		before := refs()
		var out bytes.Buffer
		err := manage(t.Context(), []string{"doctor", "-remote", "states", "-branch", name}, &out)
		if refs() != before {
			t.Fatal("doctor changed a remote ref")
		}
		if strings.Contains(out.String(), "fixture-value") || (err != nil && strings.Contains(err.Error(), "fixture-value")) {
			t.Fatal("doctor exposed state data")
		}
		if wantError != "" {
			if err == nil || !strings.Contains(err.Error(), wantError) || out.Len() != 0 {
				t.Fatalf("expected %q and no success output", wantError)
			}
			return
		}
		tip := runCommand(t, remote, "git", "rev-parse", name)
		if err != nil || !strings.Contains(out.String(), tip) || !strings.Contains(out.String(), "unlocked") {
			t.Fatal("doctor did not report the unlocked snapshot at the inspected commit")
		}
	}

	diagnose("does not exist")
	id := acquire(t, s)
	release(t, s, id, false)
	diagnose("no Terraform snapshot")
	id = acquire(t, s)
	update(t, s, "invalid fixture-value", false)
	release(t, s, id, false)
	diagnose("Terraform v4")
	id = acquire(t, s)
	update(t, s, testState, false)
	diagnose("locked")
	release(t, s, id, false)
	diagnose("")
	writeFile(t, recipientsFile, recipients(key, identity(t)), 0600)
	diagnose("recipients differ")
	t.Setenv(keyEnv, "fixture-value")
	diagnose("secret key")
}
