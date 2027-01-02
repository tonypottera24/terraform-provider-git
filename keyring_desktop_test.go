//go:build darwin || windows

package main

import (
	"crypto/rand"
	"errors"
	"os"
	"testing"

	"github.com/zalando/go-keyring"
)

// The native stores are tied to the OS login, not HOME. Restrict writes to a
// disposable hosted VM and use a separate, random account for each checkout.
func TestDesktopKeyring(t *testing.T) {
	config, tool := terraformFixture(t)
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
		t.Fatal("desktop keyring acceptance requires a disposable GitHub-hosted runner")
	}
	clearIdentityEnv(t)
	remote := repository(t)
	enroll := func() keyringDevice {
		t.Helper()
		account := "test-" + rand.Text() + "@example.invalid"
		if _, err := keyring.Get(identityService, account); !errors.Is(err, keyring.ErrNotFound) {
			t.Fatal("could not confirm an empty test account")
		}
		t.Cleanup(func() {
			if err := keyring.Delete(identityService, account); err != nil && !errors.Is(err, keyring.ErrNotFound) {
				t.Error("could not remove the test identity")
			}
			if _, err := keyring.Get(identityService, account); !errors.Is(err, keyring.ErrNotFound) {
				t.Error("could not confirm removal of the test identity")
			}
		})
		return enrollDevice(t, config, tool, account, nil)
	}

	first, second := enroll(), enroll()
	checkKeyringState(t, remote, first, second, func(t *testing.T) string {
		// Switch Git accounts without modifying the original keyring entry.
		t.Setenv("GIT_CONFIG_COUNT", "1")
		t.Setenv("GIT_CONFIG_KEY_0", "user.email")
		t.Setenv("GIT_CONFIG_VALUE_0", "missing-"+rand.Text()+"@example.invalid")
		return "no age identity for Git user.email"
	})
}
