package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"filippo.io/age"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	ss "github.com/hashicorp/terraform-plugin-framework/statestore"
	"github.com/hashicorp/terraform-plugin-framework/statestore/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type branchStore struct {
	client   *client
	tempRoot string
}

var _ ss.StateStoreWithConfigure = (*branchStore)(nil)
var _ ss.StateStoreWithValidateConfig = (*branchStore)(nil)

// The framework instantiates a store for each RPC. Share lock ownership only
// within this provider instance, never through a global or a local lock file.
type client struct {
	branch
	keys
	requireExisting bool
	mu              sync.Mutex
	heldID, heldTip string
	heldDir         string
}

func (*branchStore) Metadata(_ context.Context, req ss.MetadataRequest, r *ss.MetadataResponse) {
	r.TypeName = req.ProviderTypeName + "_branch"
}

func (*branchStore) Schema(_ context.Context, _ ss.SchemaRequest, r *ss.SchemaResponse) {
	r.Schema = schema.Schema{Attributes: map[string]schema.Attribute{
		"encrypt":          schema.BoolAttribute{Optional: true, Description: "Encrypt snapshots with age (default true). Set false to commit plaintext state and sensitive values to Git history."},
		"require_existing": schema.BoolAttribute{Optional: true, Description: "Require the remote branch to exist. Defaults to false."},
		"branch":           schema.StringAttribute{Required: true, Description: "Short name of the dedicated state branch, e.g. state/network. Names starting with refs/ are rejected."},
		"remote":           schema.StringAttribute{Optional: true, Description: "SSH remote configured in this checkout. Defaults to origin. An explicit name must be non-empty and cannot start with a dash."},
	}}
}

// Validation can run without a checkout or keys. Leave remote resolution
// and identity checks to Initialize, which can also run without validation.
func (*branchStore) ValidateConfig(ctx context.Context, req ss.ValidateConfigRequest, r *ss.ValidateConfigResponse) {
	branchPath, remotePath := path.Root("branch"), path.Root("remote")
	var name, remote types.String
	r.Diagnostics.Append(req.Config.GetAttribute(ctx, branchPath, &name)...)
	r.Diagnostics.Append(req.Config.GetAttribute(ctx, remotePath, &remote)...)
	if r.Diagnostics.HasError() {
		return
	}
	if !name.IsNull() && !name.IsUnknown() {
		if _, err := branchRef(ctx, name.ValueString()); err != nil {
			r.Diagnostics.AddAttributeError(branchPath, "Invalid Git state branch", err.Error())
		}
	}
	if !remote.IsNull() && !remote.IsUnknown() {
		if err := validateRemoteName(remote.ValueString()); err != nil {
			r.Diagnostics.AddAttributeError(remotePath, "Invalid Git remote name", err.Error())
		}
	}
}

func (*branchStore) Initialize(ctx context.Context, req ss.InitializeRequest, r *ss.InitializeResponse) {
	var cfg struct {
		Encrypt         types.Bool   `tfsdk:"encrypt"`
		RequireExisting types.Bool   `tfsdk:"require_existing"`
		Branch          types.String `tfsdk:"branch"`
		Remote          types.String `tfsdk:"remote"`
	}
	r.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if r.Diagnostics.HasError() {
		return
	}
	if cfg.Encrypt.IsUnknown() {
		r.Diagnostics.AddError("Invalid Git state configuration", "encrypt must be known before accessing state.")
		return
	}
	if cfg.RequireExisting.IsUnknown() {
		r.Diagnostics.AddError("Invalid Git state configuration", "require_existing must be known before accessing state.")
		return
	}
	remote := cfg.Remote.ValueString()
	if cfg.Remote.IsNull() {
		remote = "origin"
	}
	b, err := resolve(ctx, remote, cfg.Branch.ValueString())
	if err != nil {
		r.Diagnostics.AddError("Invalid Git state configuration", err.Error())
		return
	}
	// Only an explicit false can turn encryption off. Missing keys must fail closed.
	b.plaintext = !cfg.Encrypt.IsNull() && !cfg.Encrypt.ValueBool()
	k, err := b.stateKeys(ctx)
	if err != nil {
		r.Diagnostics.AddError("Invalid Git state encryption settings", err.Error())
		return
	}
	r.StateStoreData = &client{branch: b, keys: k, requireExisting: cfg.RequireExisting.ValueBool()}
}

func (s *branchStore) Configure(_ context.Context, req ss.ConfigureRequest, r *ss.ConfigureResponse) {
	// Offline schema queries may call Configure before Initialize.
	if req.StateStoreData == nil {
		return
	}
	var ok bool
	s.client, ok = req.StateStoreData.(*client)
	if !ok || s.client == nil {
		r.Diagnostics.AddError("Git state initialization failed", "Missing state store client.")
	}
}

func (*branchStore) GetStates(_ context.Context, _ ss.GetStatesRequest, r *ss.GetStatesResponse) {
	r.StateIDs = []string{"default"}
}

func (*branchStore) DeleteState(_ context.Context, _ ss.DeleteStateRequest, r *ss.DeleteStateResponse) {
	r.Diagnostics.AddError("State deletion is disabled", "The only workspace is default. Manage branch retirement explicitly in Git.")
}

func (k keys) encrypt(plain []byte) ([]byte, error) {
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, k.recipients...)
	if err != nil {
		return nil, err
	}
	if _, err = w.Write(plain); err != nil {
		return nil, err
	}
	if err = w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decrypt(data []byte, key *age.HybridIdentity) ([]byte, error) {
	r, err := age.Decrypt(bytes.NewReader(data), key)
	if err != nil {
		return nil, errors.New("cannot decrypt state, verify the age identity and branch")
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		return nil, errors.New("encrypted state is incomplete or corrupt")
	}
	return plain, nil
}

// Check the state envelope only. Keep the original bytes for import because
// re-encoding the snapshot can lose metadata.
func validateSnapshot(data []byte) error {
	var state struct {
		Version          int                        `json:"version"`
		TerraformVersion string                     `json:"terraform_version"`
		Lineage          string                     `json:"lineage"`
		Serial           *uint64                    `json:"serial"`
		Outputs          map[string]json.RawMessage `json:"outputs"`
		Resources        []json.RawMessage          `json:"resources"`
		Backend          json.RawMessage            `json:"backend"`
		StateStore       json.RawMessage            `json:"state_store"`
	}
	if json.Unmarshal(data, &state) != nil || state.Version != 4 ||
		strings.TrimSpace(state.TerraformVersion) == "" || strings.TrimSpace(state.Lineage) == "" ||
		state.Serial == nil || state.Outputs == nil || state.Resources == nil ||
		state.Backend != nil || state.StateStore != nil {
		return errors.New("expected a Terraform v4 state snapshot with lineage and serial")
	}
	return nil
}

type transaction struct {
	dir string
	snapshot
	info  ss.LockInfo
	plain []byte
}

var errStaleLock = errors.New("the lock or branch tip changed since acquisition, refusing a stale operation")

func (c *client) currentSnapshot(ctx context.Context, dir string) (snapshot, error) {
	if c.heldDir == "" {
		return c.branch.load(ctx, dir)
	}
	// Only reuse objects for the exact commit we published. FETCH_HEAD
	// predates the lock and any subsequent checkpoints.
	tip, err := c.head(ctx, dir)
	if err != nil {
		return snapshot{}, err
	}
	if tip == "" || tip != c.heldTip {
		return snapshot{}, errStaleLock
	}
	return c.readSnapshot(ctx, dir, tip)
}

func (c *client) inspect(ctx context.Context, dir string) (*transaction, error) {
	s, err := c.currentSnapshot(ctx, dir)
	if err != nil {
		return nil, err
	}
	tx := &transaction{dir: dir, snapshot: s}
	if s.tip == "" {
		if c.requireExisting {
			return nil, errors.New("required Git state branch does not exist, verify the remote and branch")
		}
		return tx, nil
	}
	if c.plaintext {
		tx.plain = s.state
	} else {
		// A stale checkout must never restore removed recipients or drop a new member.
		if s.recipients == nil {
			return nil, errors.New("state has no recipient list, migrate the unlocked alpha.1 branch explicitly")
		}
		if !bytes.Equal(s.recipients, c.manifest) {
			return nil, errors.New("state recipients differ from .age-recipients, update your checkout or explicitly rekey the unlocked branch")
		}
		tx.plain, err = decrypt(s.state, c.key)
		if err != nil {
			return nil, err
		}
	}
	if s.lock != nil && (json.Unmarshal(s.lock, &tx.info) != nil || tx.info.ID == "") {
		return nil, errors.New("invalid lock metadata, inspect the branch before continuing")
	}
	return tx, nil
}

func (s *branchStore) run(ctx context.Context, id string, d *diag.Diagnostics, fn func(*transaction) error) {
	if id != "default" {
		d.AddError("Unsupported workspace", "Use the default workspace and configure a separate branch per state.")
		return
	}
	c := s.client
	if c == nil {
		d.AddError("Uninitialized Git state store", "Initialize the provider before accessing state.")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	dir := c.heldDir
	if dir == "" {
		var err error
		dir, err = bareRepository(ctx, s.tempRoot)
		if err != nil {
			d.AddError("Cannot create Git working directory", err.Error())
			return
		}
	}
	tx, err := c.inspect(ctx, dir)
	if err == nil && c.heldID != "" && (tx.info.ID != c.heldID || tx.tip != c.heldTip) {
		err = errStaleLock
	}
	if err == nil {
		err = fn(tx)
	}
	if err != nil {
		d.AddError("Git state operation failed", err.Error())
	}
	if c.heldID != "" && !d.HasError() && ctx.Err() == nil {
		c.heldDir = dir
		return
	}
	// On failure retain the expected lock ID and tip, never the objects.
	// A later unlock must fetch and verify the remote state again.
	c.heldDir = ""
	if err := os.RemoveAll(dir); err != nil {
		d.AddWarning("Git cleanup failed", "Could not remove the temporary state repository.")
	}
}

func (s *branchStore) Read(ctx context.Context, req ss.ReadRequest, r *ss.ReadResponse) {
	s.run(ctx, req.StateID, &r.Diagnostics, func(t *transaction) error {
		r.StateBytes = t.plain
		return nil
	})
}

// Framework v1.19 uses a shared rand.Rand for lock IDs. Independent
// provider clients can request IDs concurrently in a single process.
var lockInfoMu sync.Mutex

func newLockInfo(req ss.LockRequest) ss.LockInfo {
	lockInfoMu.Lock()
	defer lockInfoMu.Unlock()
	return ss.NewLockInfo(req)
}

func (s *branchStore) Lock(ctx context.Context, req ss.LockRequest, r *ss.LockResponse) {
	s.run(ctx, req.StateID, &r.Diagnostics, func(t *transaction) error {
		if t.info.ID != "" {
			r.Diagnostics.Append(ss.WorkspaceAlreadyLockedDiagnostic(req, t.info))
			return nil
		}
		c := s.client
		if t.tip == "" && !c.plaintext {
			// An initial plan can lock and unlock before any resources exist.
			// Bind even an empty snapshot to the initial recipient list.
			data, err := c.encrypt(nil)
			if err != nil {
				return err
			}
			t.state = data
			t.recipients = c.manifest
		}
		info := newLockInfo(req)
		// Commit authors identify writers. Avoid publishing local host names.
		info.Who = ""
		data, err := json.Marshal(info)
		if err != nil {
			return err
		}
		t.lock = data
		tip, err := c.publish(ctx, t.dir, t.snapshot, "Lock Terraform state")
		if err != nil {
			return fmt.Errorf("lock attempt %s: %w", info.ID, err)
		}
		c.heldID, c.heldTip = info.ID, tip
		r.LockID = info.ID
		return nil
	})
}

func (s *branchStore) Write(ctx context.Context, req ss.WriteRequest, r *ss.WriteResponse) {
	s.run(ctx, req.StateID, &r.Diagnostics, func(t *transaction) error {
		c := s.client
		if c.heldID == "" {
			return errors.New("writes require a lock acquired by this client")
		}
		if len(req.StateBytes) == 0 {
			return errors.New("refusing to replace the snapshot with an empty state")
		}
		t.state = req.StateBytes
		if !c.plaintext {
			data, err := c.encrypt(req.StateBytes)
			if err != nil {
				return err
			}
			t.state = data
		}
		tip, err := c.publish(ctx, t.dir, t.snapshot, "Update Terraform state")
		if err != nil {
			return err
		}
		c.heldTip = tip
		return nil
	})
}

func (s *branchStore) Unlock(ctx context.Context, req ss.UnlockRequest, r *ss.UnlockResponse) {
	s.run(ctx, req.StateID, &r.Diagnostics, func(t *transaction) error {
		// force-unlock runs in a fresh process and must supply the exact remote ID.
		if req.LockID == "" || req.LockID != t.info.ID {
			return errors.New("the lock ID does not match an active lock on this branch")
		}
		t.lock = nil
		_, err := s.client.publish(ctx, t.dir, t.snapshot, "Unlock Terraform state")
		if err == nil {
			s.client.heldID, s.client.heldTip = "", ""
		}
		return err
	})
}
