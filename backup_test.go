package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	builtinAddr     = "terraform.io/builtin/terraform"
	placeholderAddr = "example.com/testing/provider"
)

// The local backend is the positive control for the same edits on Git.
func checkLocalBackups(t *testing.T) {
	for _, option := range []string{"", " -backup=manual.backup"} {
		root := cliRoot(t.TempDir())
		writeFile(t, filepath.Join(string(root), "main.tf"), `resource "terraform_data" "example" {}`, 0600)
		root.run(t, "init -input=false")
		root.run(t, "apply -auto-approve")
		for _, command := range []string{
			"state mv" + option + " terraform_data.example terraform_data.moved",
			"state replace-provider -auto-approve" + option + " " + builtinAddr + " " + placeholderAddr,
			"state replace-provider -auto-approve" + option + " " + placeholderAddr + " " + builtinAddr,
			"state rm" + option + " terraform_data.moved",
		} {
			before := root.run(t, "state pull")
			root.run(t, command)
			if root.run(t, "state pull") == before {
				t.Fatalf("%s did not edit local state", command)
			}
			root.checkBackup(t, command, before, true)
		}
	}
}

// Inspect the CLI's backup files, not the active state or .terraform backend
// metadata. Git also retains the pre-edit snapshot, checked separately in edit.
func (root cliRoot) checkBackup(t *testing.T, command, before string, local bool) {
	t.Helper()
	var backups []string
	err := filepath.WalkDir(string(root), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(entry.Name(), ".backup") {
			backups = append(backups, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !local && len(backups) == 0 {
		t.Logf("%s: no local backup", command)
		return
	}
	if len(backups) != 1 {
		t.Fatalf("%s: expected one backup, found %d", command, len(backups))
	}
	path := backups[0]
	if strings.Contains(command, "-backup=") && path != filepath.Join(string(root), "manual.backup") {
		t.Fatalf("%s: backup missing from requested path", command)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(data), []byte(before)) {
		t.Fatalf("%s: backup differs from the pre-edit snapshot", command)
	}
	t.Logf("%s: verified pre-edit state in %s", command, filepath.Base(path))
	// Edits in the same second can reuse the same timestamped path.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
