package main

import (
	"bytes"
	"os"
	"os/exec"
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
	key, teammate := identity(t), identity(t)
	t.Setenv("TF_ENABLE_PLUGGABLE_STATE_STORAGE", "1")
	t.Setenv("CHECKPOINT_DISABLE", "1")
	t.Setenv(keyEnv, key.String())
	dir := t.TempDir()
	mirror := filepath.Join(dir, "mirror")
	base := filepath.Join(mirror, "registry.terraform.io", "tonypottera24", "git")
	platform := runtime.GOOS + "_" + runtime.GOARCH
	release := os.Getenv("TF_ACC_RELEASE")
	dest := base
	if release == "" {
		dest = filepath.Join(base, version, platform)
	}
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if release == "" {
		runCommand(t, ".", "go", "build", "-o", filepath.Join(dest, "terraform-provider-git_v"+version), ".")
	} else {
		// Install the exact packed release through Terraform's filesystem mirror.
		name := "terraform-provider-git_" + release + "_" + platform + ".zip"
		archive, err := filepath.Abs(filepath.Join("dist", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(archive, filepath.Join(dest, name)); err != nil {
			t.Fatal(err)
		}
		t.Logf("testing release archive %s", name)
	}
	rc := filepath.Join(dir, "terraform.rc")
	writeFile(t, rc, "provider_installation {\n filesystem_mirror {\n  path = \""+mirror+"\"\n }\n}\n", 0600)
	t.Setenv("TF_CLI_CONFIG_FILE", rc)
	config, err := os.ReadFile("examples/basic/main.tf")
	if err != nil {
		t.Fatal(err)
	}
	if release != "" {
		config = bytes.Replace(config, []byte(version), []byte(release), 1)
	}
	config = append(config, []byte(`
output "state_ref" {
  value = provider::git::branch_ref("state/demo")
}
`)...)
	checkout := func() string {
		wd := t.TempDir()
		runCommand(t, wd, "git", "init", "-q")
		runCommand(t, wd, "git", "remote", "add", "origin", testURL)
		writeFile(t, filepath.Join(wd, "main.tf"), string(config), 0600)
		writeFile(t, filepath.Join(wd, recipientsFile), recipients(key, teammate), 0600)
		runCommand(t, wd, "terraform", "init", "-input=false", "-no-color")
		return wd
	}
	a := checkout()
	runCommand(t, a, "terraform", "plan", "-input=false", "-no-color", "-out=saved.tfplan")
	runCommand(t, a, "terraform", "apply", "-input=false", "-no-color", "saved.tfplan")
	t.Setenv(keyEnv, teammate.String())
	b := checkout()
	if got := runCommand(t, b, "terraform", "output", "-raw", "state_ref"); got != "refs/heads/state/demo" {
		t.Fatalf("unexpected Git reference: %q", got)
	}
	if got := runCommand(t, b, "terraform", "state", "list"); got != "terraform_data.example" {
		t.Fatalf("unexpected resources: %q", got)
	}
	abandoned := acquire(t, store(key, "state/demo", teammate))
	runCommand(t, b, "terraform", "force-unlock", "-force", abandoned)
	runCommand(t, b, "terraform", "plan", "-input=false", "-detailed-exitcode", "-no-color")
	if got := runCommand(t, remote, "git", "ls-tree", "--name-only", "state/demo"); got != recipientsFile+"\n"+stateFile {
		t.Fatalf("unexpected state tree: %s", got)
	}
	if strings.Contains(runCommand(t, remote, "git", "show", "state/demo:"+stateFile), "hello from Git") {
		t.Fatal("state is visible in Git")
	}

	// Import this Terraform-generated snapshot into a fresh Git repository.
	// Both local builds and release ZIPs must expose the management command.
	source := runCommand(t, b, "terraform", "state", "pull")
	empty := repository(t)
	serveSource(t, "success", b, empty, "state/demo", source)
	pin := version
	if release != "" {
		pin = release
	}
	tool := filepath.Join(b, ".terraform", "providers", "registry.terraform.io", "tonypottera24", "git", pin, platform, "terraform-provider-git_v"+pin)
	runCommand(t, b, tool, "import-s3", "-branch", "state/demo", "-bucket", "fixture", "-key", "root.tfstate", "-version-id", "reviewed")
	t.Setenv(keyEnv, key.String())
	diagnosis := runCommand(t, b, tool, "doctor", "-branch", "state/demo")
	if !strings.Contains(diagnosis, runCommand(t, empty, "git", "rev-parse", "state/demo")) {
		t.Fatal("doctor did not identify the imported commit")
	}
	config = bytes.Replace(config, []byte(`branch = "state/demo"`), []byte(`branch = "state/demo"
    require_existing = true`), 1)
	imported := checkout()
	if got := runCommand(t, imported, "terraform", "state", "pull"); got != source {
		t.Fatal("import changed the state snapshot or its metadata")
	}
	runCommand(t, imported, "terraform", "plan", "-input=false", "-detailed-exitcode", "-no-color")

	// Simulate a missing branch after successful initialization. Even an
	// unlocked read must not turn a missing snapshot into an empty plan.
	missing := repository(t)
	for _, lock := range []string{"true", "false"} {
		cmd := exec.CommandContext(t.Context(), "terraform", "plan", "-input=false", "-lock="+lock, "-no-color")
		cmd.Dir = imported
		out, err := cmd.CombinedOutput()
		if err == nil || !bytes.Contains(out, []byte("required Git state branch")) {
			t.Fatalf("expected missing branch error with -lock=%s", lock)
		}
		if runCommand(t, missing, "git", "for-each-ref") != "" {
			t.Fatal("plan created a missing branch")
		}
	}
}
