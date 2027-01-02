package main

import (
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const motoStateKey = "state/terraform.tfstate"

// Exercise the real S3 backend, the installed provider executable and a new
// Git checkout. Scripted S3 responses in TestImportS3 cover races and faults.
func TestTerraformS3Import(t *testing.T) {
	port, ok := os.LookupEnv("TF_ACC_MOTO_PORT")
	if !ok {
		t.Skip("set TF_ACC_MOTO_PORT to the local Moto service port")
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		t.Fatal("expected a local Moto TCP port")
	}
	hcl, toolPath := terraformFixture(t)
	source, client, bucket := motoSource(t, n)
	old, _ := sourceObject(t, client, bucket)
	source.run(t, "apply -replace=terraform_data.example -auto-approve -no-color")
	source.run(t, "plan -input=false -detailed-exitcode -no-color")
	reviewed, raw := sourceObject(t, client, bucket)
	if old == reviewed {
		t.Fatal("replacement did not create a new S3 version")
	}
	before := source.run(t, "state pull")
	snapshot := decodeSnapshot(t, before)
	snapshot.resource(t, "example")
	if snapshot.Lineage == "" || snapshot.Serial == 0 {
		t.Fatal("expected a versioned source snapshot")
	}

	for _, mode := range []string{"encrypted", "plaintext"} {
		t.Run(mode, func(t *testing.T) {
			remote := testBareRepository(t)
			openSSH(t, remote)
			const name = "state/demo"
			args := []string{"import-s3", "-bucket", bucket, "-key", motoStateKey, "-branch", name}
			dest, public := hcl, ""
			var reader *branchStore
			if mode == "encrypted" {
				id := identity(t)
				t.Setenv(keyEnv, id.String())
				public = recipients(id)
				reader = store(id, name)
			} else {
				args = append(args, "-encrypt=false")
				dest = plaintextConfig(hcl)
				reader = plainStore(name)
			}
			wd := writeRoot(t, dest, public)
			runCommand(t, wd, "terraform", "init", "-backend=false", "-input=false", "-no-color")
			importVersion := func(t *testing.T, version, wantError string) {
				t.Helper()
				versions := bucketHistory(t, client, bucket)
				cmd := exec.CommandContext(t.Context(), filepath.Join(wd, toolPath), append(args, "-version-id", version)...)
				cmd.Dir = wd
				out, err := cmd.CombinedOutput()
				after := bucketHistory(t, client, bucket)
				if !reflect.DeepEqual(versions.Versions, after.Versions) || !reflect.DeepEqual(versions.DeleteMarkers, after.DeleteMarkers) {
					t.Fatal("import changed S3 state or lock history")
				}
				if wantError == "" {
					if err != nil || strings.TrimSpace(string(out)) != runCommand(t, remote, "git", "rev-parse", name) {
						t.Fatalf("import did not confirm the published commit: %v %s", err, out)
					}
					return
				}
				if err == nil || !strings.Contains(string(out), wantError) {
					t.Fatalf("expected %q, got %v: %s", wantError, err, out)
				}
				if runCommand(t, remote, "git", "for-each-ref") != "" {
					t.Fatal("rejected import created a Git ref")
				}
			}
			t.Run("superseded version", func(t *testing.T) {
				importVersion(t, old, "does not match the reviewed version ID")
			})
			t.Run("active S3 lock", func(t *testing.T) {
				ctx, decline := holdReplacement(t, string(source))
				defer decline()
				lock := &s3.HeadObjectInput{Bucket: &bucket, Key: aws.String(motoStateKey + ".tflock")}
				waiter := s3.NewObjectExistsWaiter(client, func(o *s3.ObjectExistsWaiterOptions) {
					// The default five-second delay dominates each loopback lock check.
					o.MinDelay = 100 * time.Millisecond
				})
				if err := waiter.Wait(ctx, lock, 15*time.Second); err != nil {
					t.Fatal(err)
				}
				importVersion(t, reviewed, "S3 state is locked")
			})
			importVersion(t, reviewed, "")
			// Check the original bytes as well as Terraform's normalized output.
			read(t, reader, string(raw))
			fresh := cliRoot(checkout(t, dest, public))
			if fresh.run(t, "state pull") != before {
				t.Fatal("import changed the Terraform snapshot, resource IDs or metadata")
			}
			fresh.run(t, "plan -input=false -detailed-exitcode -no-color")
		})
	}
}

func motoSource(t *testing.T, port uint64) (cliRoot, *s3.Client, string) {
	t.Helper()
	source := cliRoot(t.TempDir())
	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	useTestS3(t, string(source), endpoint)
	cfg, err := config.LoadDefaultConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	client := s3.NewFromConfig(cfg)
	bucket := "tf-git-" + strings.ToLower(rand.Text())
	if _, err := client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: &bucket}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.PutBucketVersioning(t.Context(), &s3.PutBucketVersioningInput{
		Bucket:                  &bucket,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
	}); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(string(source), "main.tf"), fmt.Sprintf(`terraform {
  backend "s3" {
    bucket       = %q
    key          = %q
    region       = "us-east-1"
    use_lockfile = true

    # The isolated service has a loopback address and needs no IAM or STS.
    endpoints                   = { s3 = %q }
    use_path_style              = true
    skip_credentials_validation = true
    skip_requesting_account_id  = true
  }
}

resource "terraform_data" "example" {
  input = "hello from Git"
}
`, bucket, motoStateKey, endpoint), 0600)
	source.run(t, "init -input=false -no-color")
	source.run(t, "apply -auto-approve -no-color")
	return source, client, bucket
}

func sourceObject(t *testing.T, client *s3.Client, bucket string) (string, []byte) {
	t.Helper()
	obj, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: &bucket, Key: aws.String(motoStateKey)})
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Body.Close()
	raw, err := io.ReadAll(obj.Body)
	if err != nil {
		t.Fatal(err)
	}
	id := aws.ToString(obj.VersionId)
	if id == "" || id == "null" {
		t.Fatal("missing S3 version ID")
	}
	return id, raw
}

// Compare the whole disposable bucket around each command. Terraform itself
// creates and deletes lock files outside these intervals.
func bucketHistory(t *testing.T, client *s3.Client, bucket string) *s3.ListObjectVersionsOutput {
	t.Helper()
	all, err := client.ListObjectVersions(t.Context(), &s3.ListObjectVersionsInput{Bucket: &bucket})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToBool(all.IsTruncated) || len(all.Versions) < 2 || len(all.DeleteMarkers) == 0 {
		t.Fatal("expected complete state and lock history")
	}
	return all
}
