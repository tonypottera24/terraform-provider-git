package main

import (
	"encoding/json"
	"errors"
	"net/http"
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
