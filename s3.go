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

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/logging"
)

// A one-time copy of a reviewed current S3 version. The operator must stop
// writers for the entire cutover. Read-only checks cannot reserve the source.
type s3Source struct {
	bucket, key, version string
}

func (s s3Source) check(ctx context.Context, client *s3.Client) error {
	_, err := client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: &s.bucket, Key: aws.String(s.key + ".tflock"),
	})
	if err == nil {
		return errors.New("S3 state is locked, wait for the writer to finish")
	}
	var missing *types.NotFound
	if !errors.As(err, &missing) {
		return errors.New("cannot confirm absence of the S3 lock, check GetObject and ListBucket permissions")
	}
	head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &s.key})
	if err != nil {
		return errors.New("cannot check the current S3 state, verify the bucket, key, region and permissions")
	}
	if aws.ToString(head.VersionId) != s.version {
		return errors.New("current S3 state does not match the reviewed version ID")
	}
	return nil
}

func (s s3Source) read(ctx context.Context, client *s3.Client) ([]byte, error) {
	if err := s.check(ctx, client); err != nil {
		return nil, err
	}
	// Never fetch a historical version. Check the actual GET response as well
	// as HEAD in case a newer object arrived between the requests.
	obj, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &s.key})
	if err != nil {
		return nil, errors.New("cannot read S3 state, check GetObject and any KMS permissions")
	}
	defer obj.Body.Close()
	if aws.ToString(obj.VersionId) != s.version {
		return nil, errors.New("S3 state changed during download")
	}
	data, err := io.ReadAll(obj.Body)
	if err != nil || obj.ContentLength == nil || int64(len(data)) != *obj.ContentLength {
		return nil, errors.New("S3 state download failed or was incomplete")
	}
	if !validState(data) {
		return nil, errors.New("expected a Terraform v4 state snapshot with lineage and serial")
	}
	return data, nil
}

// Check the state envelope only. Never round-trip through JSON or Terraform's
// state push command: even a numerically equivalent rewrite can lose metadata.
func validState(data []byte) bool {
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
	return json.Unmarshal(data, &state) == nil && state.Version == 4 &&
		strings.TrimSpace(state.TerraformVersion) != "" && strings.TrimSpace(state.Lineage) != "" &&
		state.Serial != nil && state.Outputs != nil && state.Resources != nil &&
		state.Backend == nil && state.StateStore == nil
}

func (s s3Source) importState(ctx context.Context, b branch, k keys) (string, error) {
	dir, err := bareRepository(ctx)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if head, err := b.head(ctx, dir); err != nil {
		return "", err
	} else if head != "" {
		return "", errors.New("destination branch exists, import requires a new branch")
	}
	// Keep SDK diagnostics (including object names and request details) private.
	cfg, err := config.LoadDefaultConfig(ctx, config.WithLogger(logging.Nop{}))
	if err != nil || cfg.Region == "" {
		return "", errors.New("configure an AWS region and credentials for the S3 source")
	}
	client := s3.NewFromConfig(cfg)
	plain, err := s.read(ctx, client)
	if err != nil {
		return "", err
	}
	ciphertext, err := k.encryptVerified(plain)
	if err != nil {
		return "", err
	}
	if err := s.check(ctx, client); err != nil {
		return "", err
	}
	// An empty parent makes publish require an absent ref on the server.
	// No intermediate empty state or unlocked framework write is involved.
	tip, err := b.publish(ctx, dir, snapshot{state: ciphertext, recipients: k.manifest}, "Import Terraform state")
	if err != nil {
		return "", err
	}
	// A failed postcondition must never silently switch writers or roll back
	// a branch that another operator might already be using.
	got, err := b.load(ctx, dir)
	if err != nil || got.tip != tip || got.lock != nil || !bytes.Equal(got.recipients, k.manifest) ||
		!bytes.Equal(got.state, ciphertext) {
		return "", fmt.Errorf("published %s but could not verify the Git snapshot, keep writers paused and inspect the branch", tip)
	}
	if err := s.check(ctx, client); err != nil {
		return "", fmt.Errorf("published %s but source verification failed, keep writers paused and inspect both stores: %w", tip, err)
	}
	return tip, nil
}
