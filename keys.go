package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"filippo.io/age"
	"github.com/zalando/go-keyring"
)

const (
	keyEnv          = "TF_GIT_AGE_IDENTITY"
	previousKeyEnv  = "TF_GIT_PREVIOUS_AGE_IDENTITY"
	identityService = "registry.terraform.io/tonypottera24/git/age"
)

type keys struct {
	key        *age.HybridIdentity
	recipients []age.Recipient
	manifest   []byte
}

func (b branch) stateKeys(ctx context.Context) (keys, error) {
	if b.plaintext {
		return keys{}, nil
	}
	data, err := os.ReadFile(recipientsFile)
	if err != nil {
		return keys{}, errors.New("cannot read .age-recipients in the Terraform root")
	}
	id, err := currentIdentity(ctx)
	if err != nil {
		return keys{}, err
	}
	return parseKeys(data, id)
}

// Store only canonical public recipients on the state branch. Reordering
// lines or editing comments in the root module doesn't change membership.
func parseKeys(data []byte, id *age.HybridIdentity) (keys, error) {
	recipients, err := age.ParsePostQuantumRecipients(bytes.NewReader(data))
	if err != nil {
		return keys{}, errors.New("expected one native age hybrid public key per line in .age-recipients")
	}
	names := make([]string, len(recipients))
	for i, r := range recipients {
		pub, ok := r.(*age.HybridRecipient)
		if !ok {
			return keys{}, errors.New("only native age hybrid recipients are supported")
		}
		names[i] = pub.String()
	}
	slices.Sort(names)
	if len(slices.Compact(names)) != len(names) {
		return keys{}, errors.New("duplicate public key in .age-recipients")
	}
	if !slices.Contains(names, id.Recipient().String()) {
		return keys{}, errors.New("this identity is missing from .age-recipients")
	}
	return keys{key: id, recipients: recipients, manifest: []byte(strings.Join(names, "\n") + "\n")}, nil
}

func envIdentity(name string) (*age.HybridIdentity, error) {
	id, err := age.ParseHybridIdentity(strings.TrimSpace(os.Getenv(name)))
	if err != nil {
		return nil, errors.New("expected one native age hybrid secret key in " + name)
	}
	return id, nil
}

func account(ctx context.Context) (string, error) {
	out, err := git(ctx, "", nil, "config", "--get", "user.email")
	email := strings.TrimSpace(string(out))
	if err != nil || email == "" || strings.ContainsAny(email, "\r\n\x00") {
		return "", errors.New("configure Git user.email for the local keyring account")
	}
	return email, nil
}

func currentIdentity(ctx context.Context) (*age.HybridIdentity, error) {
	// An explicit CI identity selects the secret source, even if misconfigured.
	// Never retry with another principal after a missing or invalid secret.
	if _, set := os.LookupEnv(keyEnv); set {
		return envIdentity(keyEnv)
	}
	user, err := account(ctx)
	if err != nil {
		return nil, err
	}
	return storedIdentity(user)
}

func storedIdentity(user string) (*age.HybridIdentity, error) {
	raw, err := keyring.Get(identityService, user)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, errors.New("no age identity for Git user.email, run key init for a new identity or restore the existing one")
	}
	if err != nil {
		return nil, errors.New("cannot access the OS keyring, check that it is available and unlocked")
	}
	id, err := age.ParseHybridIdentity(raw)
	if err != nil {
		return nil, errors.New("invalid age identity in OS keyring")
	}
	return id, nil
}

// Initialization is explicit. A missing local credential during an ordinary
// Terraform invocation must never create or replace a key.
func initIdentity(ctx context.Context) (*age.HybridIdentity, error) {
	if _, set := os.LookupEnv(keyEnv); set {
		return nil, errors.New("unset " + keyEnv + " before initializing a local identity")
	}
	user, err := account(ctx)
	if err != nil {
		return nil, err
	}
	// Keyring Set replaces existing items. Serialize concurrent initializers
	// on this device and check the selected account before generating a key.
	dir, err := os.UserCacheDir()
	if err != nil {
		return nil, errors.New("cannot locate the user cache directory")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, errors.New("cannot access the user cache directory")
	}
	lock := filepath.Join(dir, "terraform-provider-git-key-init.lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		return nil, errors.New("cannot acquire terraform-provider-git-key-init.lock in the user cache, check for another initialization")
	}
	defer os.Remove(lock)
	_, err = keyring.Get(identityService, user)
	if err == nil {
		return nil, errors.New("identity already exists, run key public to display its recipient")
	}
	if !errors.Is(err, keyring.ErrNotFound) {
		return nil, errors.New("cannot access the OS keyring, check that it is available and unlocked")
	}
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return nil, errors.New("cannot generate age identity")
	}
	if err = keyring.Set(identityService, user, id.String()); err != nil {
		return nil, errors.New("could not save age identity in OS keyring")
	}
	stored, err := storedIdentity(user)
	if err != nil || stored.Recipient().String() != id.Recipient().String() {
		return nil, errors.New("could not verify saved identity, check the keyring before retrying")
	}
	return stored, nil
}
