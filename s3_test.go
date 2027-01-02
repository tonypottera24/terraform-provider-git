package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const testState = `{
 "version": 4, "terraform_version": "1.17.0-alpha20260827",
 "serial": 9007199254740993, "lineage": "efe71f64-0498-4d1a-a752-06abbdc2f15b",
 "outputs": {"test":{"sensitive":true,"value":"fixture-value","type":"string"}},
 "resources": [], "check_results": null
}
`

// Only S3 is simulated. Exercise SDK status handling, the management command,
// the SSH Git transport fixture and the ordinary state-store reader together.
func TestImportS3(t *testing.T) {
	const name = "state/from-s3"
	for _, scenario := range []string{
		"success", "plaintext", "missing version", "wrong version", "locked", "lock access denied",
		"change during get", "truncated", "malformed", "lock before push",
		"change after push", "competing writer",
	} {
		t.Run(scenario, func(t *testing.T) {
			remote := repository(t)
			wd := t.TempDir()
			t.Chdir(wd)
			runCommand(t, wd, "git", "init", "-q")
			runCommand(t, wd, "git", "remote", "add", "states", testURL)
			operator, teammate := identity(t), identity(t)
			if scenario != "plaintext" {
				writeFile(t, filepath.Join(wd, recipientsFile), recipients(operator, teammate), 0600)
				t.Setenv(keyEnv, operator.String())
			}
			var competingTip string
			if scenario == "competing writer" {
				runCommand(t, wd, "git", "commit", "--allow-empty", "-qm", "competing state")
				competingTip = runCommand(t, wd, "git", "rev-parse", "HEAD")
			}
			serveSource(t, scenario, wd, remote, name, testState)
			args := []string{"import-s3", "-branch", name, "-remote", "states", "-bucket", "fixture", "-key", "root.tfstate", "-version-id", "reviewed"}
			if scenario == "plaintext" {
				args = append(args, "-encrypt=false")
			}
			var out bytes.Buffer
			if scenario == "success" {
				for _, v := range []string{"", "null"} {
					args[len(args)-1] = v
					if err := manage(t.Context(), args, &out); err == nil || !strings.Contains(err.Error(), "non-null") {
						t.Fatal("expected a required, non-null version ID")
					}
				}
				args[len(args)-1] = "reviewed"
			}
			err := manage(t.Context(), args, &out)
			tip := runCommand(t, remote, "git", "for-each-ref", "--format=%(objectname)", "refs/heads/"+name)
			if scenario != "success" && scenario != "plaintext" {
				if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "fixture-value") {
					t.Fatalf("expected a safe failure: %v", err)
				}
				if scenario == "change after push" {
					if tip == "" || !strings.Contains(err.Error(), tip) {
						t.Fatal("unverified publication must identify the exact commit")
					}
					read(t, store(operator, name, teammate), testState)
					return
				}
				if tip != competingTip {
					t.Fatal("unexpected branch creation on failure")
				}
				return
			}
			if err != nil || tip == "" || out.String() != tip+"\n" {
				t.Fatalf("expected the published commit only: %v", err)
			}
			wantFiles := recipientsFile + "\n" + stateFile
			if scenario == "plaintext" {
				wantFiles = plainStateFile
				read(t, plainStore(name), testState)
			} else {
				read(t, store(teammate, name, operator), testState)
			}
			if runCommand(t, remote, "git", "ls-tree", "--name-only", name) != wantFiles {
				t.Fatal("unexpected file or lock on imported branch")
			}
			out.Reset()
			if err := manage(t.Context(), args, &out); err == nil || out.Len() != 0 || runCommand(t, remote, "git", "rev-parse", name) != tip {
				t.Fatal("duplicate import was not rejected")
			}
		})
	}
}

func serveSource(t *testing.T, scenario, wd, remote, name, state string) {
	t.Helper()
	var downloaded atomic.Bool
	// The lock preflight runs before GET. Inject races at the source
	// recheck, without replacing any Git implementation.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if r.Method != "HEAD" && r.Method != "GET" || r.URL.Query().Has("versionId") {
			t.Error("expected only current-object HEAD and GET requests")
			w.WriteHeader(400)
			return
		}
		if path == "/fixture/root.tfstate.tflock" && r.Method == "HEAD" {
			switch {
			case scenario == "locked", scenario == "lock before push" && downloaded.Load():
				w.WriteHeader(200)
			case scenario == "lock access denied":
				w.WriteHeader(403)
			default:
				w.WriteHeader(404)
			}
			return
		}
		if path != "/fixture/root.tfstate" {
			t.Error("unexpected S3 object")
			w.WriteHeader(400)
			return
		}

		version := "reviewed"
		afterPush := scenario == "change after push" &&
			exec.CommandContext(t.Context(), "git", "-C", remote, "show-ref", "--verify", "--quiet", "refs/heads/"+name).Run() == nil
		if scenario == "wrong version" || (scenario == "change during get" && r.Method == "GET") || afterPush {
			version = "newer"
		}
		if scenario != "missing version" {
			w.Header().Set("X-Amz-Version-Id", version)
		}
		if r.Method == "GET" {
			if scenario == "competing writer" {
				// Insert a competing ref after the destination preflight.
				if err := exec.CommandContext(t.Context(), "git", "-C", wd, "push", "-q", remote, "HEAD:refs/heads/"+name).Run(); err != nil {
					t.Errorf("competing push: %v", err)
				}
			}
			downloaded.Store(true)
			data := state
			switch scenario {
			case "truncated":
				w.Header().Set("Content-Length", fmt.Sprint(len(data)+10))
			case "malformed":
				data = strings.Replace(data, "9007199254740993", "null", 1)
			}
			fmt.Fprint(w, data)
		}
	}))
	t.Cleanup(server.Close)
	useTestS3(t, wd, server.URL)
}

func useTestS3(t *testing.T, wd, endpoint string) {
	t.Helper()
	// Keep the SDK and Terraform on the same isolated source, including
	// when the caller has a custom AWS configuration.
	t.Setenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "false")
	t.Setenv("AWS_ENDPOINT_URL", endpoint)
	t.Setenv("AWS_ENDPOINT_URL_S3", endpoint)
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_ACCESS_KEY_ID", "fixture")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture")
	t.Setenv("AWS_SESSION_TOKEN", "fixture")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(wd, "empty-config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(wd, "empty-credentials"))
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}
