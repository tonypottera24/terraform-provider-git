package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"filippo.io/age"
)

func manage(ctx context.Context, args []string, out io.Writer) error {
	if args[0] == "key" {
		if len(args) != 2 || (args[1] != "init" && args[1] != "public") {
			return errors.New("usage: key init | key public")
		}
		get := currentIdentity
		if args[1] == "init" {
			get = initIdentity
		}
		id, err := get(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, id.Recipient().String())
		return err
	}

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	// Avoid echoing unrecognized user input to the terminal.
	flags.SetOutput(io.Discard)
	remote := flags.String("remote", "origin", "Git remote name")
	name := flags.String("branch", "", "short state branch name")
	var source s3Source
	var expect string
	requiresTip := args[0] == "migrate" || args[0] == "rekey"
	usage := "usage: " + args[0] + " -branch NAME [-remote NAME]"
	encrypt := true
	if args[0] == "import-s3" || args[0] == "doctor" {
		flags.BoolVar(&encrypt, "encrypt", true, "use age encryption")
		usage += " [-encrypt=false]"
	}
	if args[0] == "import-s3" {
		flags.StringVar(&source.bucket, "bucket", "", "S3 bucket")
		flags.StringVar(&source.key, "key", "", "state object key")
		flags.StringVar(&source.version, "version-id", "", "reviewed S3 object version")
		usage += " -bucket BUCKET -key KEY -version-id VERSION_ID"
	} else if requiresTip {
		flags.StringVar(&expect, "expect", "", "reviewed tip commit ID")
		usage += " -expect FULL_COMMIT_ID"
	}
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *name == "" {
		return errors.New(usage)
	}
	if args[0] == "import-s3" {
		if source.bucket == "" || source.key == "" || source.version == "" || source.version == "null" {
			return errors.New(usage + " (requires a non-null version ID)")
		}
	} else if requiresTip && expect == "" {
		return errors.New(usage)
	}
	b, err := resolve(ctx, *remote, *name)
	if err != nil {
		return err
	}
	b.plaintext = !encrypt
	k, err := b.stateKeys(ctx)
	if err != nil {
		return err
	}
	if args[0] == "doctor" {
		return doctor(ctx, b, k, out)
	}
	var tip string
	if args[0] == "import-s3" {
		tip, err = source.importState(ctx, b, k)
	} else {
		var previous *age.HybridIdentity
		if args[0] == "migrate" {
			previous, err = envIdentity(previousKeyEnv)
			if err != nil {
				return err
			}
			if bytes.Contains(k.manifest, []byte(previous.Recipient().String())) {
				return errors.New("remove the old shared identity from the new recipient list")
			}
		}
		tip, err = b.rekey(ctx, expect, k, previous)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, tip)
	return err
}

// Read only the current tip. A write probe or a temporary lock would itself
// change the branch being diagnosed.
func doctor(ctx context.Context, b branch, k keys, out io.Writer) error {
	dir, err := bareRepository(ctx, "")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	c := client{branch: b, keys: k, requireExisting: true}
	tx, err := c.inspect(ctx, dir)
	if err != nil {
		return err
	}
	if tx.info.ID != "" {
		return errors.New("Git state is locked, confirm the operation has finished before retrying")
	}
	if len(tx.plain) == 0 {
		return errors.New("branch exists but has no Terraform snapshot yet")
	}
	if err := validateSnapshot(tx.plain); err != nil {
		return err
	}
	status := "recipients match, Terraform v4 snapshot decrypted"
	if b.plaintext {
		status = "plaintext Terraform v4 snapshot"
	}
	_, err = fmt.Fprintf(out, "Git state at %s: %s, unlocked\n", tx.tip, status)
	return err
}

// One conditional push replaces both the ciphertext and recipient list.
// A competing lock or update changes the parent and invalidates this push.
func (b branch) rekey(ctx context.Context, expect string, k keys, previous *age.HybridIdentity) (string, error) {
	dir, err := bareRepository(ctx, "")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	s, err := b.load(ctx, dir)
	if err != nil {
		return "", err
	}
	if s.tip == "" || s.tip != expect {
		return "", errors.New("expected an existing state branch at the reviewed commit")
	}
	if s.lock != nil {
		return "", errors.New("cannot change recipients while the state branch is locked")
	}
	source := k.key
	if previous != nil {
		if s.recipients != nil {
			return "", errors.New("this branch already has a recipient list, use rekey")
		}
		source = previous
	} else {
		if s.recipients == nil {
			return "", errors.New("use migrate for an alpha.1 branch")
		}
		old, err := parseKeys(s.recipients, source)
		if err != nil || !bytes.Equal(old.manifest, s.recipients) {
			return "", errors.New("cannot confirm membership in the current state recipient list")
		}
		if bytes.Equal(s.recipients, k.manifest) {
			return "", errors.New("state recipients are unchanged")
		}
	}
	plain, err := decrypt(s.state, source)
	if err != nil {
		return "", err
	}
	s.state, err = k.encryptVerified(plain)
	if err != nil {
		return "", err
	}
	s.recipients = k.manifest
	return b.publish(ctx, dir, s, "Update Terraform state recipients")
}

func (k keys) encryptVerified(plain []byte) ([]byte, error) {
	ciphertext, err := k.encrypt(plain)
	if err != nil {
		return nil, err
	}
	check, err := decrypt(ciphertext, k.key)
	if err != nil || !bytes.Equal(check, plain) {
		return nil, errors.New("could not verify encrypted state")
	}
	return ciphertext, nil
}
