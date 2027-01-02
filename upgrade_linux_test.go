package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2/hclsimple"
	"golang.org/x/mod/semver"
)

// GitHub can return releases out of version order. A source build has no
// release tag and should exercise the newest published alpha.
func previousAlpha(tags []string, target string) string {
	var previous string
	for _, tag := range tags {
		if !isAlphaTag(tag) || (target != "" && semver.Compare(tag, target) >= 0) {
			continue
		}
		if previous == "" || semver.Compare(tag, previous) > 0 {
			previous = tag
		}
	}
	return previous
}

func TestPreviousAlpha(t *testing.T) {
	tags := []string{"v0.2.0-alpha.1", "v0.1.0-alpha.10", "v0.1.0-alpha.9", "v1.0.0", "invalid", "v0.1.0-alpha.2"}
	for target, want := range map[string]string{
		"":                "v0.2.0-alpha.1",
		"v0.2.0-alpha.1":  "v0.1.0-alpha.10",
		"v0.1.0-alpha.10": "v0.1.0-alpha.9",
		"v0.1.0-alpha.2":  "",
	} {
		if got := previousAlpha(tags, target); got != want {
			t.Errorf("previous release for %q = %q, want %q", target, got, want)
		}
	}
}

func TestProviderUpgrade(t *testing.T) {
	from := os.Getenv("TF_ACC_UPGRADE_FROM")
	if from == "" {
		t.Skip("set TF_ACC_UPGRADE_FROM to a published provider tag or previous")
	}
	if runtime.GOARCH != "amd64" || os.Getenv("TF_ACC") != "1" {
		t.Fatal("upgrade tests require TF_ACC=1 on Linux amd64")
	}
	var target string
	pin := version
	if release := os.Getenv("TF_ACC_RELEASE"); release != "" {
		target = "v" + release
		if !isAlphaTag(target) {
			t.Fatal("expected an alpha release as the upgrade target")
		}
		pin = release
	}
	if from == "previous" {
		data, err := os.ReadFile(os.Getenv("TF_ACC_RELEASE_LIST"))
		if err != nil {
			t.Fatal(err)
		}
		from = previousAlpha(strings.Fields(string(data)), target)
	}
	if !isAlphaTag(from) || (target != "" && semver.Compare(from, target) >= 0) {
		t.Fatal("upgrade requires an earlier published alpha")
	}
	t.Logf("upgrading %s to %s on linux_amd64", from, pin)
	// The temporary mirror must supply both versions, even on a developer machine.
	t.Setenv("TF_PLUGIN_CACHE_DIR", "")
	mirror, gitDir := terraformMirror(t)
	// Let Terraform authenticate the locked random package once for both modes.
	runCommand(t, upgradeFixture, "terraform", "providers", "mirror", "-platform=linux_amd64", mirror)
	next, _ := installProvider(t, gitDir)
	signedRelease(t, from).download(t, "linux_amd64", gitDir)
	oldPin := strings.TrimPrefix(from, "v")
	old := exampleConfig(t, oldPin)
	t.Setenv("TF_INPUT", "false")
	t.Run("encrypted", func(t *testing.T) {
		key := identity(t)
		t.Setenv(keyEnv, key.String())
		checkUpgrade(t, oldPin, pin, old, next, recipients(key))
	})
	t.Run("plaintext", func(t *testing.T) {
		t.Setenv(keyEnv, "invalid")
		checkUpgrade(t, oldPin, pin, plaintextConfig(old), plaintextConfig(next), "")
	})
}

const (
	upgradeFixture = "testdata/upgrade"
	gitAddress     = "registry.terraform.io/tonypottera24/git"
	randomAddress  = "registry.terraform.io/hashicorp/random"
)

type providerLock struct {
	Address     string   `hcl:"address,label"`
	Version     string   `hcl:"version"`
	Constraints string   `hcl:"constraints,optional"`
	Hashes      []string `hcl:"hashes"`
}

func readProviderLocks(t *testing.T, dir string) map[string]providerLock {
	t.Helper()
	var lock struct {
		Providers []providerLock `hcl:"provider,block"`
	}
	if err := hclsimple.DecodeFile(filepath.Join(dir, ".terraform.lock.hcl"), nil, &lock); err != nil {
		t.Fatal(err)
	}
	byAddress := make(map[string]providerLock)
	for _, p := range lock.Providers {
		// Compare checksums independently of the order in which Terraform writes them.
		slices.Sort(p.Hashes)
		byAddress[p.Address] = p
	}
	return byAddress
}

func (root cliRoot) checkUpgradeLocks(t *testing.T, step, gitVersion string, random providerLock) {
	t.Helper()
	var info struct {
		Selections map[string]string `json:"provider_selections"`
	}
	if err := json.Unmarshal([]byte(root.run(t, "version -json")), &info); err != nil {
		t.Fatal(err)
	}
	if info.Selections[gitAddress] != gitVersion {
		t.Fatalf("%s: dependency lock did not select git %s", step, gitVersion)
	}
	got := readProviderLocks(t, string(root))[randomAddress]
	if info.Selections[randomAddress] != random.Version || got.Version != random.Version {
		t.Fatalf("%s: expected random %s, selected %q, locked %q", step, random.Version, info.Selections[randomAddress], got.Version)
	}
	if !slices.Equal(got.Hashes, random.Hashes) {
		t.Fatalf("%s: random checksums changed", step)
	}
	t.Logf("%s: git %s, random %s with %d checksums", step, gitVersion, got.Version, len(got.Hashes))
}

func checkUpgrade(t *testing.T, from, to string, old, next []byte, public string) {
	remote := repository(t)
	tip := func() string { return runCommand(t, remote, "git", "rev-parse", "state/demo") }
	// Only the working checkouts use random. The migration destination lock
	// must contain Git alone, as in the documented upgrade procedure.
	project := func(config []byte) string {
		t.Helper()
		dir := writeRoot(t, config, public)
		if err := os.CopyFS(dir, os.DirFS(upgradeFixture)); err != nil {
			t.Fatal(err)
		}
		cliRoot(dir).run(t, "init -input=false -no-color")
		return dir
	}
	dir := project(old)
	root := cliRoot(dir)
	random := readProviderLocks(t, upgradeFixture)[randomAddress]
	if random.Version == "" || len(random.Hashes) == 0 {
		t.Fatal("expected a locked random provider with checksums")
	}
	root.checkUpgradeLocks(t, "initial init", from, random)
	root.run(t, "apply -auto-approve")
	before := root.run(t, "state pull")
	original := decodeSnapshot(t, before)
	id := original.resource(t, "example").Instances[0].Attributes.ID
	marker := original.resource(t, "marker").Instances[0].Attributes.ID
	if original.Lineage == "" || original.Serial == 0 {
		t.Fatal("expected a saved snapshot before upgrade")
	}
	start := tip()
	files := plainStateFile
	if public != "" {
		files = recipientsFile + "\n" + stateFile
	}
	if runCommand(t, remote, "git", "ls-tree", "--name-only", start) != files {
		t.Fatal("expected an unlocked snapshot in the requested storage format")
	}

	// Prepare the new dependency lock separately. Keep the original root and
	// its old lock in place until Terraform performs the same-branch upgrade.
	candidate := writeRoot(t, next, public)
	cliRoot(candidate).run(t, "init -backend=false -input=false")
	destination := readProviderLocks(t, candidate)
	if len(destination) != 1 || destination[gitAddress].Version != to {
		t.Fatalf("expected only git %s in the destination lock", to)
	}
	writeFile(t, filepath.Join(dir, "main.tf"), string(next), 0600)
	instructions := filepath.Join(dir, "from.tfmigrate.hcl")
	writeFile(t, instructions, migrationSource(from, public != ""), 0600)
	runCommand(t, dir, "terraform", "state", "migrate", "-upgrade", "-input=false", "-no-color",
		"-source-provider-lock-file=.terraform.lock.hcl", "-destination-provider-lock-file="+filepath.Join(candidate, ".terraform.lock.hcl"))
	root.checkUpgradeLocks(t, "state migrate -upgrade", to, random)
	if tip() != start {
		t.Fatal("state migrate -upgrade changed the Git tip")
	}
	if err := os.Remove(instructions); err != nil {
		t.Fatal(err)
	}
	root.run(t, "init -input=false")
	root.checkUpgradeLocks(t, "post-upgrade init", to, random)
	if root.run(t, "state pull") != before || tip() != start {
		t.Fatal("snapshot or Git tip changed after reinitialization")
	}
	root.run(t, "plan -detailed-exitcode")

	// A second checkout must observe the lock and then the committed update.
	changed := bytes.Replace(next, []byte("hello from Git"), []byte("after upgrade"), 1)
	peer := cliRoot(project(next))
	checkLockedPlan(t, remote, dir, string(peer))
	for _, wd := range []string{dir, string(peer)} {
		writeFile(t, filepath.Join(wd, "main.tf"), string(changed), 0600)
	}
	root.run(t, "apply -auto-approve")
	updated := decodeSnapshot(t, peer.run(t, "state pull"))
	if updated.Lineage != original.Lineage || updated.Serial <= original.Serial || updated.resource(t, "example").Instances[0].Attributes.ID != id {
		t.Fatal("expected a higher serial with unchanged lineage and resource ID")
	}
	if updated.resource(t, "marker").Instances[0].Attributes.ID != marker {
		t.Fatal("the unrelated random_id changed")
	}
	peer.run(t, "plan -detailed-exitcode")
	if runCommand(t, remote, "git", "ls-tree", "--name-only", tip()) != files {
		t.Fatal("update changed storage format or left a lock")
	}
	runCommand(t, remote, "git", "merge-base", "--is-ancestor", start, tip())
	runCommand(t, remote, "git", "diff", "--exit-code", start, tip(), "--", recipientsFile)
	t.Logf("clean plan, lock contention and update verified, serial %d -> %d", original.Serial, updated.Serial)
}
