package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Install the source build or an exact release ZIP in a private CLI mirror.
func terraformFixture(t *testing.T) ([]byte, string) {
	t.Helper()
	_, gitDir := terraformMirror(t)
	return installProvider(t, gitDir)
}

func terraformMirror(t *testing.T) (root, gitDir string) {
	t.Helper()
	if os.Getenv("TF_ACC") != "1" {
		t.Skip("set TF_ACC=1 with the pinned Terraform alpha on PATH")
	}
	t.Setenv("TF_ENABLE_PLUGGABLE_STATE_STORAGE", "1")
	t.Setenv("CHECKPOINT_DISABLE", "1")
	dir := t.TempDir()
	mirror := filepath.Join(dir, "mirror")
	rc := filepath.Join(dir, "terraform.rc")
	writeFile(t, rc, "provider_installation {\n filesystem_mirror {\n  path = \""+filepath.ToSlash(mirror)+"\"\n }\n}\n", 0600)
	t.Setenv("TF_CLI_CONFIG_FILE", rc)
	return mirror, filepath.Join(mirror, "registry.terraform.io", "tonypottera24", "git")
}

func installProvider(t *testing.T, base string) ([]byte, string) {
	t.Helper()
	platform := runtime.GOOS + "_" + runtime.GOARCH
	release := os.Getenv("TF_ACC_RELEASE")
	pin := release
	dest := base
	if release == "" {
		pin = version
		dest = filepath.Join(base, pin, platform)
	}
	executable := "terraform-provider-git_v" + pin
	if runtime.GOOS == "windows" {
		executable += ".exe"
	}
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if release == "" {
		runCommand(t, ".", "go", "build", "-o", filepath.Join(dest, executable), ".")
	} else {
		// Install the exact packed release through Terraform's filesystem mirror.
		name := "terraform-provider-git_" + release + "_" + platform + ".zip"
		// Copy the ZIP so the mirror needs no Windows symlink privileges.
		archive, err := os.ReadFile(filepath.Join("dist", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dest, name), archive, 0600); err != nil {
			t.Fatal(err)
		}
		t.Logf("testing release archive %s", name)
	}
	tool := filepath.Join(".terraform", "providers", "registry.terraform.io", "tonypottera24", "git", pin, platform, executable)
	return exampleConfig(t, pin), tool
}

func exampleConfig(t *testing.T, pin string) []byte {
	t.Helper()
	config, err := os.ReadFile("examples/basic/main.tf")
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Replace(config, []byte(version), []byte(pin), 1)
}

// Exercise the actual experimental protocol, including fresh provider instances
// and force-unlock from a different checkout. Only the SSH transport is local.
func TestTerraform(t *testing.T) {
	mirror, gitDir := terraformMirror(t)
	config, toolPath := installProvider(t, gitDir)
	t.Run("local backups", checkLocalBackups)
	t.Run("query", func(t *testing.T) { checkQueries(t, mirror, config) })
	remote := repository(t)
	key, teammate := identity(t), identity(t)
	t.Setenv(keyEnv, key.String())
	config = append(config, []byte(`
output "state_ref" {
  value = provider::git::branch_ref("state/demo")
}
`)...)
	publicKeys := recipients(key, teammate)
	t.Run("native encrypted", func(t *testing.T) {
		checkNativeCLI(t, config, publicKeys, func() *branchStore { return store(teammate, "state/demo", key) })
	})
	t.Run("native plaintext", func(t *testing.T) {
		t.Setenv(keyEnv, "invalid")
		checkNativeCLI(t, plaintextConfig(config), "", func() *branchStore { return plainStore("state/demo") })
	})
	a := checkout(t, config, publicKeys)
	runCommand(t, a, "terraform", "plan", "-input=false", "-no-color", "-out=saved.tfplan")
	runCommand(t, a, "terraform", "apply", "-input=false", "-no-color", "saved.tfplan")
	t.Setenv(keyEnv, teammate.String())
	b := checkout(t, config, publicKeys)
	if got := runCommand(t, b, "terraform", "output", "-raw", "state_ref"); got != "refs/heads/state/demo" {
		t.Fatalf("unexpected Git reference: %q", got)
	}
	if got := runCommand(t, b, "terraform", "state", "list"); got != "terraform_data.example" {
		t.Fatalf("unexpected resources: %q", got)
	}
	t.Run("encrypted contention", func(t *testing.T) {
		checkLockedPlan(t, remote, a, b)
	})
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
	tool := filepath.Join(b, toolPath)
	runCommand(t, b, tool, "import-s3", "-branch", "state/demo", "-bucket", "fixture", "-key", "root.tfstate", "-version-id", "reviewed")
	t.Setenv(keyEnv, key.String())
	diagnosis := runCommand(t, b, tool, "doctor", "-branch", "state/demo")
	if !strings.Contains(diagnosis, runCommand(t, empty, "git", "rev-parse", "state/demo")) {
		t.Fatal("doctor did not identify the imported commit")
	}
	guarded := requireExistingConfig(config)
	imported := checkout(t, guarded, publicKeys)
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

	t.Run("plaintext across checkouts", func(t *testing.T) {
		// No recipients file. A broken local age setting must be irrelevant.
		remote := repository(t)
		t.Setenv(keyEnv, "invalid")
		first := checkout(t, plaintextConfig(config), "")
		runCommand(t, first, "terraform", "plan", "-input=false", "-no-color", "-out=saved.tfplan")
		runCommand(t, first, "terraform", "apply", "-input=false", "-no-color", "saved.tfplan")
		saved := runCommand(t, first, "terraform", "state", "pull")
		if got := runCommand(t, remote, "git", "show", "state/demo:"+plainStateFile); got != saved {
			t.Fatal("Git does not contain the Terraform snapshot")
		}
		second := checkout(t, plaintextConfig(guarded), "")
		if got := runCommand(t, second, "terraform", "state", "pull"); got != saved {
			t.Fatal("second checkout did not read the same state")
		}
		checkLockedPlan(t, remote, first, second)
		runCommand(t, second, "terraform", "plan", "-input=false", "-no-color", "-detailed-exitcode")
		if got := runCommand(t, remote, "git", "ls-tree", "--name-only", "state/demo"); got != plainStateFile {
			t.Fatal("expected only plaintext state after unlock")
		}
		if got := runCommand(t, second, tool, "doctor", "-branch", "state/demo", "-encrypt=false"); !strings.Contains(got, "plaintext") || strings.Contains(got, "hello from Git") {
			t.Fatal("expected a plaintext diagnosis without state content")
		}
	})
}

func requireExistingConfig(hcl []byte) []byte {
	return bytes.Replace(hcl, []byte(`branch = "state/demo"`), []byte(`branch = "state/demo"
    require_existing = true`), 1)
}

func plaintextConfig(hcl []byte) []byte {
	return bytes.Replace(hcl, []byte(`branch = "state/demo"`), []byte(`branch = "state/demo"
    encrypt = false`), 1)
}

func writeRoot(t *testing.T, hcl []byte, publicKeys string) string {
	t.Helper()
	wd := t.TempDir()
	runCommand(t, wd, "git", "init", "-q")
	runCommand(t, wd, "git", "remote", "add", "origin", testURL)
	writeFile(t, filepath.Join(wd, "main.tf"), string(hcl), 0600)
	if publicKeys != "" {
		writeFile(t, filepath.Join(wd, recipientsFile), publicKeys, 0600)
	}
	return wd
}

func checkout(t *testing.T, hcl []byte, publicKeys string) string {
	t.Helper()
	wd := writeRoot(t, hcl, publicKeys)
	runCommand(t, wd, "terraform", "init", "-input=false", "-no-color")
	return wd
}

// Hold a real apply on either backend. The caller observes the lock at
// the remote before testing a competing operation, then declines the apply.
func holdReplacement(t *testing.T, owner string) (context.Context, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	apply := exec.CommandContext(ctx, "terraform", "apply", "-input=true", "-no-color", "-replace=terraform_data.example")
	apply.Dir = owner
	var output bytes.Buffer
	apply.Stdout = &output
	input, err := apply.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := apply.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	return ctx, func() {
		defer cancel()
		// Decline the replacement even when a check fails.
		_, err := input.Write([]byte("no\n"))
		input.Close()
		waitErr := apply.Wait()
		if err != nil || ctx.Err() != nil || !strings.Contains(output.String(), "Apply cancelled") {
			t.Errorf("could not decline the holding apply: write=%v, wait=%v, context=%v", err, waitErr, ctx.Err())
		}
	}
}

// Keep a real apply at its approval prompt. Both early failure on the pinned
// alpha and a future timeout must leave the owner's lock and state untouched.
func checkLockedPlan(t *testing.T, remote, owner, contender string) {
	t.Helper()
	const branch = "state/demo"
	rev := func(name string) string { return runCommand(t, remote, "git", "rev-parse", name) }
	before := rev(branch)
	ctx, decline := holdReplacement(t, owner)
	defer func() {
		decline()
		if rev(branch+"^{tree}") != rev(before+"^{tree}") {
			t.Error("declined apply did not restore the original unlocked tree")
		}
	}()

	// Wait for the remote commit instead of assuming the first CLI has started.
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	held := before
	for held == before {
		select {
		case <-ctx.Done():
			t.Fatal("apply did not publish a lock")
		case <-tick.C:
			held = rev(branch)
		}
	}
	id := lockIDAt(t, remote, held)
	plan := exec.CommandContext(ctx, "terraform", "plan", "-input=false", "-no-color", "-lock-timeout=1s")
	plan.Dir = contender
	out, err := plan.CombinedOutput()
	if err == nil || plan.ProcessState == nil || plan.ProcessState.ExitCode() != 1 || !bytes.Contains(out, []byte(id)) {
		t.Errorf("contending plan must fail and identify the active lock, got %v", err)
	}
	if rev(branch) != held {
		t.Error("contending plan changed the locked branch")
	}
}

func lockIDAt(t *testing.T, remote, held string) string {
	t.Helper()
	var lock struct{ ID string }
	data := runCommand(t, remote, "git", "show", held+":"+lockFile)
	if json.Unmarshal([]byte(data), &lock) != nil || lock.ID == "" {
		t.Fatal("apply did not publish a lock ID")
	}
	return lock.ID
}
