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
	expect := flags.String("expect", "", "reviewed tip commit ID")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *name == "" || *expect == "" {
		return errors.New("usage: " + args[0] + " -branch NAME -expect FULL_COMMIT_ID [-remote NAME]")
	}
	b, err := resolve(ctx, *remote, *name)
	if err != nil {
		return err
	}
	k, err := loadKeys(ctx)
	if err != nil {
		return err
	}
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
	tip, err := b.rekey(ctx, *expect, k, previous)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, tip)
	return err
}

// One conditional push replaces both the ciphertext and recipient list.
// A competing lock or update changes the parent and invalidates this push.
func (b branch) rekey(ctx context.Context, expect string, k keys, previous *age.HybridIdentity) (string, error) {
	dir, err := os.MkdirTemp("", "terraform-git-")
	if err != nil {
		return "", errors.New("cannot create Git working directory")
	}
	defer os.RemoveAll(dir)
	if _, err := git(ctx, dir, nil, "init", "--bare", "--quiet"); err != nil {
		return "", err
	}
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
	s.state, err = k.encrypt(plain)
	if err != nil {
		return "", err
	}
	check, err := decrypt(s.state, k.key)
	if err != nil || !bytes.Equal(check, plain) {
		return "", errors.New("could not verify re-encrypted state")
	}
	s.recipients = k.manifest
	return b.publish(ctx, dir, s, "Update Terraform state recipients")
}
