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
	"github.com/tonypottera24/terraform-provider-git/internal/releasetag"
	"golang.org/x/mod/semver"
)

// GitHub can return releases out of version order. A source build has no
// release tag and should exercise the newest supported release.
func previousRelease(tags []string, target string) string {
	var previous string
	for _, tag := range tags {
		if _, err := releasetag.IsPrerelease(tag); err != nil || (target != "" && semver.Compare(tag, target) >= 0) {
			continue
		}
		if previous == "" || semver.Compare(tag, previous) > 0 {
			previous = tag
		}
	}
	return previous
}

func TestPreviousRelease(t *testing.T) {
	tags := []string{
		"v0.2.0-alpha.1", "v0.1.0-beta.10", "v0.1.0-alpha.10", "v0.1.0",
		"v0.1.0-beta.9", "v0.1.0-alpha.9", "v0.1.0-rc.1", "v1.0", "invalid",
	}
	for target, want := range map[string]string{
		"":                "v0.2.0-alpha.1",
		"v0.2.0-alpha.1":  "v0.1.0",
		"v0.1.1":          "v0.1.0",
		"v0.1.0":          "v0.1.0-beta.10",
		"v0.1.0-beta.10":  "v0.1.0-beta.9",
		"v0.1.0-beta.1":   "v0.1.0-alpha.10",
		"v0.1.0-alpha.10": "v0.1.0-alpha.9",
		"v0.1.0-alpha.9":  "",
	} {
		if got := previousRelease(tags, target); got != want {
			t.Errorf("previous release for %q = %q, want %q", target, got, want)
		}
	}
}

func TestProviderUpgrade(t *testing.T) {
	from := os.Getenv("TF_ACC_UPGRADE_FROM")
	direct := os.Getenv("TF_ACC_UPGRADE_DIRECT")
	if direct != "" && (direct != "1" || from == "") {
		t.Fatal("direct upgrades require TF_ACC_UPGRADE_DIRECT=1 and TF_ACC_UPGRADE_FROM")
	}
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
		if _, err := releasetag.IsPrerelease(target); err != nil {
			t.Fatal(err)
		}
		pin = release
	}
	candidates := []string{from}
	if from == "previous" {
		data, err := os.ReadFile(os.Getenv("TF_ACC_RELEASE_LIST"))
		if err != nil {
			t.Fatal(err)
		}
		candidates = strings.Fields(string(data))
	}
	from = previousRelease(candidates, target)
	if from == "" {
		t.Fatal("upgrade requires an earlier published alpha, beta or stable release")
	}
	t.Logf("upgrading %s to %s on linux_amd64", from, pin)
	oldPin := strings.TrimPrefix(from, "v")
	old := upgradeProvider{version: oldPin, config: exampleConfig(t, oldPin)}
	next := upgradeProvider{version: pin}
	if direct == "1" {
		if target == "" {
			t.Fatal("direct upgrades require a published TF_ACC_RELEASE")
		}
		t.Log("installing both versions directly from the public Registry")
		useDirectRegistry(t)
		// Keep the signed reference ZIPs outside Terraform's installation path.
		archives := t.TempDir()
		old.signedZIP = signedRelease(t, from).download(t, "linux_amd64", archives)
		next.signedZIP = signedRelease(t, target).download(t, "linux_amd64", archives)
		next.config = exampleConfig(t, pin)
	} else {
		// Source builds and unsigned candidates are only available in the mirror.
		gitDir := upgradeMirror(t)
		next.config, _ = installProvider(t, gitDir)
		signedRelease(t, from).download(t, "linux_amd64", gitDir)
	}
	checkUpgradeModes(t, old, next)
}

func upgradeMirror(t *testing.T) string {
	t.Helper()
	t.Setenv("TF_PLUGIN_CACHE_DIR", "")
	mirror, gitDir := terraformMirror(t)
	runCommand(t, upgradeFixture, "terraform", "providers", "mirror", "-platform=linux_amd64", mirror)
	return gitDir
}

func checkUpgradeModes(t *testing.T, old, next upgradeProvider) {
	t.Helper()
	t.Setenv("TF_INPUT", "false")
	t.Run("encrypted", func(t *testing.T) {
		key := identity(t)
		t.Setenv(keyEnv, key.String())
		checkUpgrade(t, old, next, recipients(key))
	})
	t.Run("plaintext", func(t *testing.T) {
		t.Setenv(keyEnv, "invalid")
		checkUpgrade(t, old, next, "")
	})
}

func useDirectRegistry(t *testing.T) {
	t.Helper()
	// Don't inherit CLI arguments, credentials, provider overrides or a shared data directory.
	for _, env := range os.Environ() {
		name, _, _ := strings.Cut(env, "=")
		if strings.HasPrefix(name, "TF_") {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TF_CLI_CONFIG_FILE", directCLIConfig(t, home))
	t.Setenv("TF_ENABLE_PLUGGABLE_STATE_STORAGE", "1")
	t.Setenv("CHECKPOINT_DISABLE", "1")
}

type upgradeProvider struct {
	version   string
	config    []byte
	signedZIP string // Only direct installs have an independent reference archive.
}

func (p upgradeProvider) checkInstalled(t *testing.T, dir string) {
	t.Helper()
	if p.signedZIP != "" {
		checkInstalledProvider(t, dir, p.signedZIP, p.version)
	}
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

func (root cliRoot) checkUpgradeLocks(t *testing.T, step string, git upgradeProvider, random providerLock) {
	t.Helper()
	var info struct {
		Selections map[string]string `json:"provider_selections"`
	}
	if err := json.Unmarshal([]byte(root.run(t, "version -json")), &info); err != nil {
		t.Fatal(err)
	}
	if info.Selections[gitAddress] != git.version {
		t.Fatalf("%s: dependency lock did not select git %s", step, git.version)
	}
	git.checkInstalled(t, string(root))
	got := readProviderLocks(t, string(root))[randomAddress]
	if info.Selections[randomAddress] != random.Version || got.Version != random.Version {
		t.Fatalf("%s: expected random %s, selected %q, locked %q", step, random.Version, info.Selections[randomAddress], got.Version)
	}
	if !slices.Equal(got.Hashes, random.Hashes) {
		t.Fatalf("%s: random checksums changed", step)
	}
	t.Logf("%s: git %s, random %s with %d checksums", step, git.version, got.Version, len(got.Hashes))
}

func checkUpgrade(t *testing.T, old, next upgradeProvider, public string) {
	if public == "" {
		old.config = plaintextConfig(old.config)
		next.config = plaintextConfig(next.config)
	}
	remote := repository(t)
	tip := func() string { return runCommand(t, remote, "git", "rev-parse", "state/demo") }
	random := readProviderLocks(t, upgradeFixture)[randomAddress]
	if random.Version == "" || len(random.Hashes) == 0 {
		t.Fatal("expected a locked random provider with checksums")
	}
	// Only the working checkouts use random. The migration destination lock
	// must contain Git alone, as in the documented upgrade procedure.
	project := func(provider upgradeProvider) string {
		t.Helper()
		initial := provider.config
		if provider.signedZIP != "" {
			// Noninteractive init needs a trusted lock before enabling the state store.
			initial = []byte(gitRequirement(provider.version))
		}
		dir := writeRoot(t, initial, public)
		if err := os.CopyFS(dir, os.DirFS(upgradeFixture)); err != nil {
			t.Fatal(err)
		}
		if provider.signedZIP != "" {
			cliRoot(dir).run(t, "init -backend=false -input=false -no-color")
			cliRoot(dir).checkUpgradeLocks(t, "prepare dependency lock", provider, random)
			writeFile(t, filepath.Join(dir, "main.tf"), string(provider.config), 0600)
		}
		cliRoot(dir).run(t, "init -input=false -no-color")
		cliRoot(dir).checkUpgradeLocks(t, "initial init", provider, random)
		return dir
	}
	dir := project(old)
	root := cliRoot(dir)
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
	candidate := writeRoot(t, []byte(gitRequirement(next.version)), "")
	cliRoot(candidate).run(t, "init -backend=false -input=false")
	next.checkInstalled(t, candidate)
	destination := readProviderLocks(t, candidate)
	if len(destination) != 1 || destination[gitAddress].Version != next.version {
		t.Fatalf("expected only git %s in the destination lock", next.version)
	}
	writeFile(t, filepath.Join(dir, "main.tf"), string(next.config), 0600)
	instructions := filepath.Join(dir, "from.tfmigrate.hcl")
	writeFile(t, instructions, migrationSource(old.version, public != ""), 0600)
	runCommand(t, dir, "terraform", "state", "migrate", "-upgrade", "-input=false", "-no-color",
		"-source-provider-lock-file=.terraform.lock.hcl", "-destination-provider-lock-file="+filepath.Join(candidate, ".terraform.lock.hcl"))
	root.checkUpgradeLocks(t, "state migrate -upgrade", next, random)
	if tip() != start {
		t.Fatal("state migrate -upgrade changed the Git tip")
	}
	if err := os.Remove(instructions); err != nil {
		t.Fatal(err)
	}
	root.run(t, "init -input=false")
	root.checkUpgradeLocks(t, "post-upgrade init", next, random)
	if root.run(t, "state pull") != before || tip() != start {
		t.Fatal("snapshot or Git tip changed after reinitialization")
	}
	root.run(t, "plan -detailed-exitcode")

	// A second checkout must observe the lock and then the committed update.
	changed := bytes.Replace(next.config, []byte("hello from Git"), []byte("after upgrade"), 1)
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
