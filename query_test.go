package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Use the pinned CLI's own offline list provider and query. Keep Terraform
// Core out of the Git provider's module and the fixture out of release ZIPs.
func checkQueries(t *testing.T, mirror string, config []byte) {
	pin, err := os.ReadFile(".terraform-version")
	if err != nil {
		t.Fatal(err)
	}
	var module struct{ Dir string }
	info := runCommand(t, t.TempDir(), "go", "mod", "download", "-json", "github.com/hashicorp/terraform@v"+strings.TrimSpace(string(pin)))
	if err := json.Unmarshal([]byte(info), &module); err != nil || module.Dir == "" {
		t.Fatal("missing Terraform source directory for the query fixture")
	}
	dir := filepath.Join(mirror, "registry.terraform.io", "hashicorp", "test", "1.0.0", runtime.GOOS+"_"+runtime.GOARCH)
	runCommand(t, module.Dir, "go", "build", "-mod=readonly", "-o", filepath.Join(dir, "terraform-provider-test_v1.0.0"), "./internal/provider-simple-v6/main")
	query, err := os.ReadFile(filepath.Join(module.Dir, "internal/command/e2etest/testdata/query-provider/main.tfquery.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	config = bytes.Replace(config, []byte("required_providers {"), []byte(`required_providers {
    simple = { source = "hashicorp/test", version = "1.0.0" }`), 1)
	t.Run("encrypted", func(t *testing.T) {
		key := identity(t)
		t.Setenv(keyEnv, key.String())
		checkQuery(t, config, recipients(key), query)
	})
	t.Run("plaintext", func(t *testing.T) {
		t.Setenv(keyEnv, "invalid")
		checkQuery(t, plaintextConfig(config), "", query)
	})
}

func checkQuery(t *testing.T, config []byte, public string, query []byte) {
	remote := repository(t)
	root := cliRoot(checkout(t, config, public))
	root.run(t, "apply -auto-approve")
	writeFile(t, filepath.Join(string(root), "main.tfquery.hcl"), string(query), 0600)
	before := root.run(t, "state pull")
	refs := runCommand(t, remote, "git", "for-each-ref")
	results := json.NewDecoder(strings.NewReader(root.run(t, "query -json")))
	found := 0
	for results.More() {
		var event struct {
			Result *struct {
				Address  string
				Identity struct{ ID string }
			} `json:"list_resource_found"`
		}
		if err := results.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if r := event.Result; r != nil {
			if r.Address != "list.simple_resource.test" || r.Identity.ID != "static_id" {
				t.Fatal("unexpected query result")
			}
			found++
		}
	}
	if found != 1 {
		t.Fatalf("expected one query result, got %d", found)
	}
	if root.run(t, "state pull") != before || runCommand(t, remote, "git", "for-each-ref") != refs {
		t.Fatal("query changed Git state or refs")
	}
}
