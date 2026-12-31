package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Exercise the actual experimental protocol, including fresh provider instances
// and force-unlock from a different checkout. Only the SSH transport is local.
func TestTerraform(t *testing.T) {
	if os.Getenv("TF_ACC") != "1" {
		t.Skip("set TF_ACC=1 with the pinned Terraform alpha on PATH")
	}
	remote := repository(t)
	key := identity(t)
	t.Setenv("TF_ENABLE_PLUGGABLE_STATE_STORAGE", "1")
	t.Setenv("CHECKPOINT_DISABLE", "1")
	t.Setenv(keyEnv, key.String())
	dir := t.TempDir()
	mirror := filepath.Join(dir, "mirror")
	dest := filepath.Join(mirror, "registry.terraform.io", "tonypottera24", "git", "0.1.0-dev", runtime.GOOS+"_"+runtime.GOARCH)
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	runCommand(t, ".", "go", "build", "-o", filepath.Join(dest, "terraform-provider-git_v0.1.0-dev"), ".")
	rc := filepath.Join(dir, "terraform.rc")
	writeFile(t, rc, "provider_installation {\n filesystem_mirror {\n  path = \""+mirror+"\"\n }\n}\n", 0600)
	t.Setenv("TF_CLI_CONFIG_FILE", rc)
	config, err := os.ReadFile("examples/basic/main.tf")
	if err != nil {
		t.Fatal(err)
	}
	checkout := func() string {
		wd := t.TempDir()
		runCommand(t, wd, "git", "init", "-q")
		runCommand(t, wd, "git", "remote", "add", "origin", testURL)
		writeFile(t, filepath.Join(wd, "main.tf"), string(config), 0600)
		runCommand(t, wd, "terraform", "init", "-input=false", "-no-color")
		return wd
	}
	a := checkout()
	runCommand(t, a, "terraform", "plan", "-input=false", "-no-color", "-out=saved.tfplan")
	runCommand(t, a, "terraform", "apply", "-input=false", "-no-color", "saved.tfplan")
	b := checkout()
	if got := runCommand(t, b, "terraform", "state", "list"); got != "terraform_data.example" {
		t.Fatalf("unexpected resources: %q", got)
	}
	abandoned := acquire(t, store(key, "state/demo"))
	runCommand(t, b, "terraform", "force-unlock", "-force", abandoned)
	runCommand(t, b, "terraform", "plan", "-input=false", "-detailed-exitcode", "-no-color")
	if got := runCommand(t, remote, "git", "ls-tree", "--name-only", "state/demo"); got != stateFile {
		t.Fatalf("unexpected state tree: %s", got)
	}
	if strings.Contains(runCommand(t, remote, "git", "show", "state/demo:"+stateFile), "hello from Git") {
		t.Fatal("state is visible in Git")
	}
}
