package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Each operation starts a real CLI. Keep stdout separate from warnings so JSON
// checks inspect the same bytes a downstream consumer would receive.
type cliRoot string

// Return stdout on success and the diagnostic on an expected failure.
func (root cliRoot) invoke(t *testing.T, command, stdin, wantError string) string {
	t.Helper()
	// Test arguments, including generated lock IDs, contain no whitespace.
	cmd := exec.CommandContext(t.Context(), "terraform", strings.Fields(command)...)
	cmd.Dir = string(root)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if wantError == "" {
		if err != nil {
			t.Fatalf("terraform %s: %v\n%s", command, err, &stderr)
		}
		return strings.TrimSpace(string(out))
	}
	if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(stderr.String(), wantError) {
		t.Fatalf("terraform %s: want exit 1 with %q, got %v\n%s", command, wantError, err, &stderr)
	}
	return stderr.String()
}

func (root cliRoot) run(t *testing.T, command string) string {
	t.Helper()
	return root.invoke(t, command, "", "")
}

func (root cliRoot) reject(t *testing.T, command, reason string) string {
	t.Helper()
	return root.invoke(t, command, "", reason)
}

func checkNativeCLI(t *testing.T, config []byte, public string, newClient func() *branchStore) {
	t.Setenv("TF_INPUT", "false")
	remote := repository(t)
	a := cliRoot(checkout(t, config, public))
	if len(decodeSnapshot(t, a.run(t, "state pull")).Resources) != 0 || runCommand(t, remote, "git", "for-each-ref") != "" {
		t.Fatal("first pull should report empty state without creating a branch")
	}
	a.run(t, "apply -auto-approve")
	b := cliRoot(checkout(t, config, public))
	before := b.run(t, "state pull")
	t.Run("full ref", func(t *testing.T) {
		// Older versions accepted the full ref as a literal short name.
		// Reject it even if the resulting nested branch already exists.
		const ref = "refs/heads/state/demo"
		const nested = "refs/heads/" + ref
		tip := runCommand(t, remote, "git", "show-ref", "--verify", "--hash", ref)
		for _, exists := range []bool{false, true} {
			if exists {
				runCommand(t, remote, "git", "update-ref", nested, tip)
				defer runCommand(t, remote, "git", "update-ref", "-d", nested, tip)
			}
			refs := runCommand(t, remote, "git", "for-each-ref")
			for _, guard := range []string{"false", "true"} {
				block := `branch = "refs/heads/state/demo"` + "\n    require_existing = " + guard
				hcl := bytes.Replace(config, []byte(`branch = "state/demo"`), []byte(block), 1)
				root := cliRoot(writeRoot(t, hcl, public))
				root.reject(t, "init -input=false -no-color", "short branch name")
			}
			if runCommand(t, remote, "git", "for-each-ref") != refs {
				t.Fatal("a rejected branch name changed remote refs")
			}
		}
	})
	t.Run("read", func(t *testing.T) {
		refs := runCommand(t, remote, "git", "for-each-ref")
		checkInspection(t, b)
		if runCommand(t, remote, "git", "for-each-ref") != refs {
			t.Fatal("inspection or workspace commands changed the Git refs")
		}
	})
	t.Run("plans", func(t *testing.T) {
		for _, command := range []string{
			"init -reconfigure", "init -migrate-state", "init -upgrade",
			"plan -refresh-only", "apply -refresh-only -auto-approve", "refresh",
			"plan -target=terraform_data.example", "plan -lock=false",
		} {
			a.run(t, command)
		}
		for _, flag := range []string{"-replace=terraform_data.example", "-destroy"} {
			a.run(t, "plan "+flag+" -out=change.tfplan")
			if !strings.Contains(a.run(t, "show -json change.tfplan"), `"delete"`) {
				t.Fatalf("%s plan omitted the delete action", flag)
			}
		}
	})
	t.Run("locks", func(t *testing.T) {
		id := acquire(t, newClient())
		b.run(t, "force-unlock -force "+id)
		owner := newClient()
		next := acquire(t, owner)
		held := runCommand(t, remote, "git", "rev-parse", "state/demo")
		b.reject(t, "force-unlock -force "+id, "lock ID does not match")
		b.reject(t, "force-unlock -force wrong", "lock ID does not match")
		b.reject(t, "apply -auto-approve -lock-timeout=1s", next)
		b.invoke(t, "state push -", before, "Already Locked")
		if runCommand(t, remote, "git", "rev-parse", "state/demo") != held {
			t.Fatal("a rejected operation changed the current owner's lock")
		}
		release(t, owner, next, false)
	})
	t.Run("stored identity", func(t *testing.T) {
		// terraform_data did not emit an identity at apply. Seed a separate
		// remote with a synthetic identity to check nonempty CLI output.
		repository(t)
		s := newClient()
		id := acquire(t, s)
		update(t, s, `{
  "version": 4, "serial": 1, "lineage": "fixture", "outputs": {},
  "resources": [{
    "mode": "managed", "type": "terraform_data", "name": "example",
    "provider": "provider[\"terraform.io/builtin/terraform\"]",
    "instances": [{"attributes": {"id": "fixture"}, "identity": {"id": "fixture"}}]
  }]
}`, false)
		release(t, s, id, false)
		for _, command := range []string{"state identities -json", "state identities -json terraform_data.example"} {
			var ids map[string]struct{ ID string }
			err := json.Unmarshal([]byte(b.run(t, command)), &ids)
			if err != nil || ids["terraform_data.example"].ID != "fixture" {
				t.Fatalf("%s: missing stored identity: %v", command, err)
			}
		}
	})
	t.Run("migrate", func(t *testing.T) {
		checkMigration(t, a, config, public, remote, before)
	})
	if after := b.run(t, "state pull"); after != before {
		t.Fatal("read, plan, lock or migration changed the original snapshot")
	}
	t.Run("edits", func(t *testing.T) {
		// Keep a second binding across moves, removals, imports and pushes.
		writeFile(t, filepath.Join(string(a), "keep.tf"), `resource "terraform_data" "keep" { input = "unchanged" }`, 0600)
		a.run(t, "apply -auto-approve")
		t.Run("initial push", func(t *testing.T) {
			before := b.run(t, "state pull")
			source := decodeSnapshot(t, before)
			if source.Serial <= 1 || source.Lineage == "" {
				t.Fatal("need a versioned source to detect a reset on first push")
			}
			other := bytes.Replace(config, []byte(`branch = "state/demo"`), []byte(`branch = "state/copy"`), 1)
			writer := cliRoot(checkout(t, other, public))
			writer.invoke(t, "state push -", before, "")
			reader := cliRoot(checkout(t, other, public))
			saved := reader.run(t, "state pull")
			pushed := decodeSnapshot(t, saved)
			if pushed.Lineage == "" || pushed.Serial == 0 || len(pushed.Resources) != len(source.Resources) {
				t.Fatal("initial push left an incomplete snapshot")
			}
			if b.run(t, "state pull") != before {
				t.Fatal("initial push changed the source")
			}
			for _, name := range []string{"example", "keep"} {
				if pushed.resource(t, name).Instances[0].Attributes.ID != source.resource(t, name).Instances[0].Attributes.ID {
					t.Fatalf("initial push changed the binding for %s", name)
				}
			}
			if reader.run(t, "output -raw state_ref") != b.run(t, "output -raw state_ref") {
				t.Fatal("initial push changed the output")
			}
			// The pinned CLI resets both fields on the first push (#20).
			// Check that the original snapshot cannot overwrite the new lineage.
			if pushed.Lineage != source.Lineage {
				writer.invoke(t, "state push -", before, "over unrelated state")
				if reader.run(t, "state pull") != saved {
					t.Fatal("rejected repeat push changed the destination")
				}
			} else if pushed.Serial != source.Serial {
				t.Fatal("initial push retained the lineage but changed the serial")
			}
			t.Logf("initial push preserved lineage=%t, serial %d -> %d", pushed.Lineage == source.Lineage, source.Serial, pushed.Serial)
		})
		checkEdits(t, a, b, remote, newClient())
	})
	t.Run("bad snapshot", func(t *testing.T) {
		// Inject invalid Terraform data through the store so encryption and
		// the branch layout remain valid. Never use a live remote for this.
		owner := newClient()
		lock := acquire(t, owner)
		update(t, owner, "not a state", false)
		release(t, owner, lock, false)
		head := runCommand(t, remote, "git", "rev-parse", "state/demo")
		b.reject(t, "state pull", "Failed to refresh state")
		if runCommand(t, remote, "git", "rev-parse", "state/demo") != head {
			t.Fatal("pull replaced damaged state")
		}
	})
}

func checkInspection(t *testing.T, b cliRoot) {
	for _, tc := range []struct{ command, want string }{
		{"workspace list", "* default"}, {"workspace show", "default"},
		{"state list terraform_data.example", "terraform_data.example"},
		{"state show terraform_data.example", "hello from Git"},
		{"output", "refs/heads/state/demo"}, {"output -raw state_ref", "refs/heads/state/demo"},
		{"show", "hello from Git"}, {"providers", "Providers required by state"},
		{"graph", "terraform_data.example"},
	} {
		if !strings.Contains(b.run(t, tc.command), tc.want) {
			t.Errorf("%s: missing %q", tc.command, tc.want)
		}
	}
	for _, tc := range []struct{ command, want string }{
		{"output -json", "refs/heads/state/demo"}, {"show -json", "terraform_data.example"},
		{"providers schema -json", "tonypottera24/git"},
		// This fixture has no reported identities on the pinned alpha.
		{"state identities -json", "{}"}, {"state identities -json terraform_data.example", "{}"},
	} {
		got := b.run(t, tc.command)
		if !json.Valid([]byte(got)) || !strings.Contains(got, tc.want) {
			t.Errorf("unexpected JSON from %s", tc.command)
		}
	}
	if b.invoke(t, "console", "terraform_data.example.input\n", "") != `"hello from Git"` {
		t.Error("console did not resolve stored input")
	}
	b.run(t, "workspace select default")
	b.reject(t, "workspace new other", "Unsupported workspace")
	b.reject(t, "workspace select other", "doesn't exist")
	b.reject(t, "workspace delete other", "doesn't exist")
	b.reject(t, "workspace delete default", "active workspace")
	b.reject(t, "query", "No resources to query")
	writeFile(t, filepath.Join(string(b), "native.tftest.hcl"), "run \"fixture\" {\n  command = plan\n}\n", 0600)
	t.Run("unreachable remote", func(t *testing.T) {
		t.Setenv("TEST_REMOTE", filepath.Join(t.TempDir(), "absent.git"))
		for _, command := range []string{"state pull", "providers", "providers schema -json", "graph", "show -json", "query", "console"} {
			b.reject(t, command, "Git state operation failed")
		}
		b.run(t, "validate")
		if !strings.Contains(b.run(t, "test"), "1 passed") {
			t.Fatal("test did not execute its plan")
		}
	})
}

type cliSnapshot struct {
	Serial    uint64
	Lineage   string
	Resources []cliResource
}

type cliResource struct {
	Name, Provider string
	Instances      []struct {
		Status     string
		Attributes struct {
			ID    string
			Input json.RawMessage
		}
	}
}

func (s cliSnapshot) resource(t *testing.T, name string) cliResource {
	t.Helper()
	for _, r := range s.Resources {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("missing resource %s", name)
	return cliResource{}
}

func decodeSnapshot(t *testing.T, raw string) cliSnapshot {
	t.Helper()
	var s cliSnapshot
	if err := json.Unmarshal([]byte(raw), &s); err != nil || s.Resources == nil {
		t.Fatalf("invalid snapshot: %v", err)
	}
	for _, resource := range s.Resources {
		if len(resource.Instances) != 1 || resource.Instances[0].Attributes.ID == "" {
			t.Fatalf("expected one instance with an ID for %s", resource.Name)
		}
	}
	return s
}

// A state edit can add several commits. Read the exact pre-edit snapshot
// through Git after the edit, including when the CLI left no local backup.
func (root cliRoot) edit(t *testing.T, remote string, reader *client, command string) cliSnapshot {
	t.Helper()
	tip := runCommand(t, remote, "git", "rev-parse", reader.ref)
	before := root.run(t, "state pull")
	root.run(t, command)
	root.checkBackup(t, command, before, false)
	runCommand(t, remote, "git", "merge-base", "--is-ancestor", tip, reader.ref)
	path := stateFile
	if reader.plaintext {
		path = plainStateFile
	}
	// Don't trim binary ciphertext or combine it with stderr.
	data, err := git(t.Context(), remote, nil, "cat-file", "blob", tip+":"+path)
	if err != nil {
		t.Fatal(err)
	}
	if !reader.plaintext {
		data, err = decrypt(data, reader.key)
		if err != nil {
			t.Fatal(err)
		}
	}
	if strings.TrimSpace(string(data)) != before {
		t.Fatal("historical snapshot differs from the pre-edit pull")
	}
	return decodeSnapshot(t, string(data))
}

func checkEdits(t *testing.T, a, b cliRoot, remote string, owner *branchStore) {
	before := b.run(t, "state pull")
	original := decodeSnapshot(t, before)
	if len(original.Resources) != 2 || original.Lineage == "" {
		t.Fatal("missing initial resource or lineage")
	}
	initial := original.resource(t, "example")
	initialID := initial.Instances[0].Attributes.ID
	keepID := original.resource(t, "keep").Instances[0].Attributes.ID
	previous := original
	checkWrite := func(name string) cliResource {
		t.Helper()
		current := decodeSnapshot(t, b.run(t, "state pull"))
		count := 2
		if name == "" {
			count = 1
		}
		if current.Lineage != previous.Lineage || current.Serial <= previous.Serial || len(current.Resources) != count {
			t.Fatalf("expected unchanged lineage, serial > %d and %d resources, got serial %d and %d resources", previous.Serial, count, current.Serial, len(current.Resources))
		}
		if current.resource(t, "keep").Instances[0].Attributes.ID != keepID {
			t.Fatal("unrelated binding changed")
		}
		previous = current
		if name == "" {
			return cliResource{}
		}
		return current.resource(t, name)
	}
	a.run(t, "plan -out=stale.tfplan")
	if !strings.Contains(a.run(t, "show stale.tfplan"), "No changes") {
		t.Fatal("unexpected initial plan")
	}
	// Unlike rm and replace-provider, mv rejects the local-only backup option.
	a.reject(t, "state mv -backup=manual.backup terraform_data.example terraform_data.moved", "State store initialization required")
	if _, err := os.Stat(filepath.Join(string(a), "manual.backup")); !os.IsNotExist(err) {
		t.Fatal("could not confirm the rejected move left the backup path unused")
	}
	if b.run(t, "state pull") != before {
		t.Fatal("rejected move changed the snapshot")
	}
	a.edit(t, remote, owner.client, "state mv terraform_data.example terraform_data.moved")
	moved := checkWrite("moved")
	if moved.Instances[0].Attributes.ID != initialID {
		t.Fatal("move did not preserve the binding")
	}
	current := b.run(t, "state pull")
	a.reject(t, "apply stale.tfplan", "Saved plan is stale")
	if b.run(t, "state pull") != current {
		t.Fatal("stale plan mutated state")
	}
	oldTip := runCommand(t, remote, "git", "rev-parse", "state/demo")
	a.edit(t, remote, owner.client, "state rm terraform_data.moved")
	checkWrite("")
	removed := b.run(t, "state pull")
	a.invoke(t, "state push -", before, "over newer state")
	// Give the candidate a higher serial so the lineage check is independent.
	var candidate map[string]json.RawMessage
	if err := json.Unmarshal([]byte(before), &candidate); err != nil {
		t.Fatal(err)
	}
	candidate["serial"], _ = json.Marshal(previous.Serial + 1)
	candidate["lineage"] = json.RawMessage(`"unrelated"`)
	wrong, err := json.Marshal(candidate)
	if err != nil {
		t.Fatal(err)
	}
	a.invoke(t, "state push -", string(wrong), "over unrelated state")
	if b.run(t, "state pull") != removed {
		t.Fatal("rejected push altered the snapshot")
	}
	candidate["lineage"], _ = json.Marshal(original.Lineage)
	restore, err := json.Marshal(candidate)
	if err != nil {
		t.Fatal(err)
	}
	a.invoke(t, "state push -", string(restore), "")
	if checkWrite("example").Instances[0].Attributes.ID != initialID {
		t.Fatal("state push lost the original ID")
	}
	// Compare the recipients and unlocked state to the tip before removal.
	runCommand(t, remote, "git", "diff", "--exit-code", oldTip, "state/demo", "--", recipientsFile, lockFile)
	history := a.edit(t, remote, owner.client, "state rm -backup=manual.backup terraform_data.example")
	checkWrite("")
	if history.Lineage != previous.Lineage || history.Serial >= previous.Serial {
		t.Fatal("expected an earlier snapshot of this lineage")
	}
	recoverBinding(t, a, b, remote, owner, history.resource(t, "example").Instances[0].Attributes.ID)
	if checkWrite("example").Instances[0].Attributes.ID != initialID {
		t.Fatal("recovery lost the original binding")
	}
	a.run(t, "taint terraform_data.example")
	if checkWrite("example").Instances[0].Status != "tainted" {
		t.Fatal("expected taint")
	}
	a.run(t, "untaint terraform_data.example")
	if checkWrite("example").Instances[0].Status != "" {
		t.Fatal("taint remained")
	}
	// Only rewrite the address. Never install or execute the placeholder.
	a.edit(t, remote, owner.client, "state replace-provider -auto-approve "+builtinAddr+" "+placeholderAddr)
	if !strings.Contains(checkWrite("example").Provider, placeholderAddr) {
		t.Fatal("provider address unchanged")
	}
	a.edit(t, remote, owner.client, "state replace-provider -auto-approve -backup=manual.backup "+placeholderAddr+" "+builtinAddr)
	if checkWrite("example").Provider != initial.Provider {
		t.Fatal("failed to restore original provider address")
	}
	a.run(t, "destroy -auto-approve")
	empty := decodeSnapshot(t, b.run(t, "state pull"))
	if len(empty.Resources) != 0 || empty.Serial <= previous.Serial || empty.Lineage != previous.Lineage {
		t.Fatal("destroy did not persist an empty snapshot")
	}
	head := runCommand(t, remote, "git", "rev-parse", "state/demo")
	a.reject(t, "apply -lock=false -auto-approve", "writes require a lock")
	if runCommand(t, remote, "git", "rev-parse", "state/demo") != head {
		t.Fatal("unlocked apply modified the remote")
	}
	recovery, err := os.ReadFile(filepath.Join(string(a), "errored.tfstate"))
	if err != nil || len(decodeSnapshot(t, string(recovery)).Resources) != 2 {
		t.Fatal("missing local recovery snapshot after unlocked apply")
	}
}

func recoverBinding(t *testing.T, a, b cliRoot, remote string, owner *branchStore, id string) {
	t.Helper()
	const address = "terraform_data.example"
	command := "import " + address + " " + id
	tip := func() string { return runCommand(t, remote, "git", "rev-parse", owner.client.ref) }
	lock := acquire(t, owner)
	held := tip()
	a.reject(t, command, lock)
	if tip() != held {
		t.Fatal("import changed another writer's lock")
	}
	release(t, owner, lock, false)

	reviewed := tip()
	a.run(t, command)
	imported := b.run(t, "state pull")
	if decodeSnapshot(t, imported).resource(t, "example").Instances[0].Attributes.ID != id {
		t.Fatal("import did not restore the historical ID")
	}
	// A second checkout cannot replace the binding after another writer wins.
	b.reject(t, "import "+address+" different-id", "already managed")
	if a.run(t, "state pull") != imported {
		t.Fatal("conflicting import changed the snapshot")
	}

	// Import restores the ID. Only this synthetic resource needs its input
	// reconciled. Inspect the saved plan before applying it to the fixture.
	a.run(t, "plan -out=reconcile.tfplan")
	var plan struct {
		Resources []struct {
			Address string
			Change  struct{ Actions []string }
		} `json:"resource_changes"`
	}
	if err := json.Unmarshal([]byte(a.run(t, "show -json reconcile.tfplan")), &plan); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{address: "update", "terraform_data.keep": "no-op"}
	for _, r := range plan.Resources {
		if action, ok := want[r.Address]; !ok || len(r.Change.Actions) != 1 || r.Change.Actions[0] != action {
			t.Fatalf("unexpected recovery actions for %s: %v", r.Address, r.Change.Actions)
		}
		delete(want, r.Address)
	}
	if len(want) != 0 {
		t.Fatalf("missing recovery actions: %v", want)
	}
	a.run(t, "apply reconcile.tfplan")
	a.run(t, "plan -detailed-exitcode")
	runCommand(t, remote, "git", "merge-base", "--is-ancestor", reviewed, tip())
	runCommand(t, remote, "git", "diff", "--exit-code", reviewed, tip(), "--", recipientsFile, lockFile)
}

func migrationSource(pin string, encrypted bool) string {
	return fmt.Sprintf(`state_store_provider {
  git = {
    source  = "tonypottera24/git"
    version = %q
  }
}
from {
  state_store "git_branch" {
    provider "git" {}
    branch = "state/demo"
    encrypt = %t
  }
}
`, pin, encrypted)
}

func checkMigration(t *testing.T, a cliRoot, config []byte, public, remote, before string) {
	// state migrate installs the store provider itself. Supply the dependency
	// lock from init, leaving the destination root otherwise uninitialized.
	lock, err := os.ReadFile(filepath.Join(string(a), ".terraform.lock.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	pin := os.Getenv("TF_ACC_RELEASE")
	if pin == "" {
		pin = version
	}
	fromGit := migrationSource(pin, public != "")
	destination := func(hcl []byte, from string) cliRoot {
		dir := writeRoot(t, hcl, public)
		writeFile(t, filepath.Join(dir, ".terraform.lock.hcl"), string(lock), 0600)
		writeFile(t, filepath.Join(dir, "from.tfmigrate.hcl"), from, 0600)
		return cliRoot(dir)
	}
	refs := func() string { return runCommand(t, remote, "git", "for-each-ref") }
	start := refs()
	const migrate = "state migrate -input=false -force-copy"
	local := destination([]byte(`terraform {
  backend "local" {
    path = "copy.tfstate"
  }
}
`), fromGit)
	local.run(t, migrate)
	copyState, err := os.ReadFile(filepath.Join(string(local), "copy.tfstate"))
	if err != nil || strings.TrimSpace(string(copyState)) != before {
		t.Fatal("migration did not copy the snapshot to local state")
	}

	// Reusing the same state at the same pin needs no destination write.
	destination(config, fromGit).run(t, migrate+" -upgrade")

	// On the pinned CLI, migration tries to write without acquiring a
	// destination lock (#17). A future fix needs a successful copy test.
	other := bytes.Replace(config, []byte(`branch = "state/demo"`), []byte(`branch = "state/other"`), 1)
	const noLock = "writes require a lock"
	in := destination(other, `from {
  backend "local" {
    path = "from.tfstate"
  }
}
`)
	source := filepath.Join(string(in), "from.tfstate")
	writeFile(t, source, before, 0600)
	in.reject(t, migrate, noLock)
	if data, err := os.ReadFile(source); err != nil || string(data) != before {
		t.Fatal("failed migration modified local source")
	}
	destination(other, fromGit).reject(t, migrate, noLock)
	destination(other, fromGit).reject(t, migrate+" -upgrade", noLock)
	changed := checkout(t, config, public)
	writeFile(t, filepath.Join(changed, "main.tf"), string(other), 0600)
	cliRoot(changed).reject(t, "init -migrate-state -input=false -force-copy", "State store initialization required")
	if refs() != start {
		t.Fatal("migration changed Git refs")
	}
}
