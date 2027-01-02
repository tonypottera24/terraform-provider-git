package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRegistryIndex(t *testing.T) {
	// An entry with zero platforms and an absent release both used to report "found 0".
	for _, tc := range []struct {
		name, response, want string
		absent               bool
	}{
		{"missing array", `{}`, "versions array", false},
		{"different version", `{"versions":[{"version":"other"}]}`, "no entry", true},
		{"empty platforms", `{"versions":[{"version":"test","platforms":[]}]}`, "missing platforms", false},
		{"duplicate", `{"versions":[{"version":"test","platforms":[
			{"os":"linux","arch":"arm64"},{"os":"darwin","arch":"amd64"},
			{"os":"windows","arch":"arm64"},{"os":"windows","arch":"amd64"},
			{"os":"darwin","arch":"arm64"},{"os":"linux","arch":"arm64"}
		]}]}`, "missing platforms [linux_amd64] and 1 extra", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var index registryIndex
			if err := json.Unmarshal([]byte(tc.response), &index); err != nil {
				t.Fatal(err)
			}
			err := index.check("test")
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, errVersionAbsent) != tc.absent {
				t.Fatalf("expected %q (absent=%t), got %v", tc.want, tc.absent, err)
			}
		})
	}
}

func TestRegistryCacheSummary(t *testing.T) {
	h := http.Header{
		"Age":           {"0"},
		"Last-Modified": {"Sat, 02 Jan 2027 11:08:30 GMT"},
		"X-Cache":       {"Hit from cloudfront"},
		"Set-Cookie":    {"session=fixture-secret"},
	}
	if got := cacheSummary(h); got != `Age=0 Last-Modified=2027-01-02T11:08:30Z X-Cache="Hit from cloudfront"` {
		t.Fatalf("unexpected cache summary %q", got)
	}
	for _, name := range []string{"Age", "Last-Modified", "X-Cache"} {
		h.Set(name, "fixture-secret")
	}
	if strings.Contains(cacheSummary(h), "fixture-secret") {
		t.Fatal("untrusted header value in cache summary")
	}
}

const registryFixtureVersion = "0.1.0-beta.1"

type registryResponses struct {
	index, page string
	status      int
}

func (r registryResponses) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := r.status, r.page
	switch req.URL.String() {
	case registryAPI + "/versions":
		status, body = http.StatusOK, r.index
	case registryAPI + "/" + registryFixtureVersion:
	default:
		return nil, errors.New("unexpected request")
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Set-Cookie": {"fixture-secret"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestRegistryVersionDiagnostics(t *testing.T) {
	// A stable release with the same core version cannot stand in for the requested beta.
	const missing = `{"versions":[{"version":"0.1.0"}]}`
	const match = `{"version":"0.1.0-beta.1","tag":"v0.1.0-beta.1","source":"` + releaseRepo + `"}`
	const delay = "possible listing delay"
	const both = "absent from both"
	const mismatch = "version, tag or source repository differs"
	for _, tc := range []struct {
		name, index         string
		status              int
		page, first, detail string
	}{
		{"delay", missing, 200, match, "no entry", delay},
		{"missing", missing, 404, "fixture-secret", "no entry", both},
		{"unavailable", missing, 503, "fixture-secret", "no entry", "got 503"},
		{"malformed", missing, 200, "fixture-secret", "no entry", "invalid Registry response"},
		{"version", missing, 200, strings.Replace(match, registryFixtureVersion, "0.1.0", 1), "no entry", mismatch},
		{"tag", missing, 200, strings.Replace(match, "v"+registryFixtureVersion, "v0.1.0", 1), "no entry", mismatch},
		{"source", missing, 200, strings.Replace(match, releaseRepo, "fixture-secret", 1), "no entry", mismatch},
		{"invalid_index", `{}`, 200, match, "versions array", "checked documentation"},
		{"incomplete", `{"versions":[{"version":"0.1.0-beta.1","platforms":[]}]}`, 200, match, "missing platforms", "checked documentation"},
	} {
		// Run the real failing subtests in a child so we can check their exit
		// status and diagnostics without modifying the live HTTP client.
		if selected := os.Getenv("TEST_REGISTRY_RESPONSES"); selected != "" {
			if selected != tc.name {
				continue
			}
			http.DefaultClient = &http.Client{Transport: registryResponses{tc.index, tc.page, tc.status}}
			checkRegistryVersions(t, registryFixtureVersion, func(t *testing.T, _ registryPage) {
				t.Log("checked documentation")
			})
			return
		}
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRegistryVersionDiagnostics$", "-test.v")
			cmd.Env = append(os.Environ(), "TEST_REGISTRY_RESPONSES="+tc.name)
			output, err := cmd.CombinedOutput()
			log := string(output)
			if strings.Contains(log, "fixture-secret") {
				t.Fatal("untrusted response in diagnostics")
			}
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(log, "FAIL: TestRegistryVersionDiagnostics/version_list") {
				t.Fatalf("lost version list failure (%v): %s", err, log)
			}
			if !strings.Contains(log, tc.first) || !strings.Contains(log, tc.detail) ||
				strings.Contains(log, delay) != (tc.detail == delay) || strings.Contains(log, both) != (tc.detail == both) {
				t.Fatalf("unexpected diagnosis: %s", log)
			}
			if strings.Count(log, "GET "+registryAPI+"/versions ") != 1 || strings.Count(log, "GET "+registryAPI+"/"+registryFixtureVersion+" ") != 1 {
				t.Fatalf("expected one request per endpoint: %s", log)
			}
		})
	}
}
