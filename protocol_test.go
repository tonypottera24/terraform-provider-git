package main

import (
	"slices"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	rpc "github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestBranchRefFunction(t *testing.T) {
	ctx := t.Context()
	server := providerserver.NewProtocol6(gitProvider{})()
	for _, tc := range []struct{ argument, want string }{
		{`"state/network"`, "refs/heads/state/network"},
		{`"team/refs/heads/network"`, "refs/heads/team/refs/heads/network"},
		{`"refs/heads/state/network"`, ""},
		{`"refs/tags/network"`, ""},
		{`"refs/remotes/origin/network"`, ""},
		{`"state/../main"`, ""},
	} {
		result, err := server.CallFunction(ctx, &rpc.CallFunctionRequest{
			Name: "branch_ref", Arguments: []*rpc.DynamicValue{{JSON: []byte(tc.argument)}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == "" {
			if result.Error == nil || result.Error.FunctionArgument == nil || *result.Error.FunctionArgument != 0 {
				t.Fatalf("expected an error on argument 0, got %+v", result.Error)
			}
			continue
		}
		if result.Error != nil || result.Result == nil {
			t.Fatalf("branch_ref failed: %v", result.Error)
		}
		value, err := result.Result.Unmarshal(tftypes.String)
		if err != nil {
			t.Fatal(err)
		}
		var ref string
		if err := value.As(&ref); err != nil || ref != tc.want {
			t.Fatalf("branch_ref = %q, want %q: %v", ref, tc.want, err)
		}
	}
}

func TestBranchStoreProtocol(t *testing.T) {
	ctx := t.Context()
	remote := repository(t)
	t.Chdir(t.TempDir())
	runCommand(t, ".", "git", "init", "-q")
	runCommand(t, ".", "git", "remote", "add", "origin", testURL)
	s, ok := providerserver.NewProtocol6(gitProvider{})().(rpc.ProviderServerWithStateStores)
	if !ok {
		t.Fatal("provider does not implement state store RPCs")
	}
	schema, err := s.GetProviderSchema(ctx, &rpc.GetProviderSchemaRequest{})
	if err != nil || len(schema.Diagnostics) != 0 || schema.StateStoreSchemas["git_branch"] == nil || schema.Functions["branch_ref"] == nil {
		t.Fatalf("offline provider schema missing git_branch or branch_ref: %v", err)
	}
	configure := func(config, wantError string) {
		t.Helper()
		r, err := s.ConfigureStateStore(ctx, &rpc.ConfigureStateStoreRequest{
			TypeName: "git_branch", Config: &rpc.DynamicValue{JSON: []byte(config)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if wantError == "" {
			if len(r.Diagnostics) != 0 {
				t.Fatalf("unexpected configuration diagnostics: %v", r.Diagnostics)
			}
			return
		}
		if len(r.Diagnostics) != 1 || r.Diagnostics[0].Severity != rpc.DiagnosticSeverityError || r.Diagnostics[0].Summary != wantError {
			t.Fatalf("expected %q, got %v", wantError, r.Diagnostics)
		}
	}

	const config = `{"branch":"state/protocol","remote":null}`
	configure(`{"branch":"state/protocol","remote":"missing"}`, "Invalid Git state configuration")
	configure(`{"branch":"state/protocol","remote":""}`, "Invalid Git state configuration")
	const keyError = "Invalid Git state encryption settings"
	configure(config, keyError)
	configure(`{"branch":"state/protocol","remote":null,"encrypt":true}`, keyError)
	configure(`{"branch":"state/protocol","remote":null,"encrypt":null}`, keyError)
	key := identity(t)
	writeFile(t, recipientsFile, recipients(key), 0600)
	t.Setenv(keyEnv, "invalid")
	configure(config, keyError)
	t.Setenv(keyEnv, key.String())
	const guarded = `{"branch":"state/protocol","remote":null,"require_existing":true}`
	configure(guarded, "")
	attempt := &rpc.LockStateRequest{TypeName: "git_branch", StateID: "default", Operation: "plan"}
	blocked, err := s.LockState(ctx, attempt)
	if err != nil || blocked.LockID != "" || len(blocked.Diagnostics) != 1 || blocked.Diagnostics[0].Severity != rpc.DiagnosticSeverityError {
		t.Fatalf("expected a missing branch error, got %v, %v", blocked, err)
	}
	if runCommand(t, remote, "git", "for-each-ref", "refs/heads") != "" {
		t.Fatal("guarded lock created a branch")
	}
	configure(config, "")

	states, err := s.GetStates(ctx, &rpc.GetStatesRequest{TypeName: "git_branch"})
	if err != nil || len(states.Diagnostics) != 0 || !slices.Equal(states.StateIDs, []string{"default"}) {
		t.Fatalf("expected only the default workspace: %v, %v", states, err)
	}
	lock, err := s.LockState(ctx, attempt)
	if err != nil || len(lock.Diagnostics) != 0 || lock.LockID == "" {
		t.Fatalf("lock through default remote failed: %v, %v", lock, err)
	}
	unlock, err := s.UnlockState(ctx, &rpc.UnlockStateRequest{TypeName: "git_branch", StateID: "default", LockID: lock.LockID})
	if err != nil || len(unlock.Diagnostics) != 0 {
		t.Fatalf("unlock failed: %v, %v", unlock, err)
	}
	before := runCommand(t, remote, "git", "rev-parse", "refs/heads/state/protocol")
	deletion, err := s.DeleteState(ctx, &rpc.DeleteStateRequest{TypeName: "git_branch", StateID: "default"})
	if err != nil || len(deletion.Diagnostics) != 1 || deletion.Diagnostics[0].Severity != rpc.DiagnosticSeverityError {
		t.Fatalf("expected default workspace deletion to fail: %v, %v", deletion, err)
	}
	if runCommand(t, remote, "git", "rev-parse", "refs/heads/state/protocol") != before {
		t.Fatal("deletion changed the state branch")
	}
}
