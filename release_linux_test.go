package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// These versions describe one release sequence built entirely from this checkout.
// The signed predecessor and public Registry paths stay in TestProviderUpgrade.
func TestReleaseFixtures(t *testing.T) {
	if os.Getenv("TF_ACC_RELEASE_FIXTURES") != "1" {
		t.Skip("set TF_ACC_RELEASE_FIXTURES=1 to build unsigned release archives")
	}
	if runtime.GOARCH != "amd64" || os.Getenv("TF_ACC") != "1" {
		t.Fatal("release fixtures require TF_ACC=1 on Linux amd64")
	}
	if os.Getenv("RUNNER_TEMP") == "" {
		t.Setenv("RUNNER_TEMP", t.TempDir())
	}
	t.Run("reject unsupported packages", func(t *testing.T) {
		dir := releaseDist(t)
		for _, tag := range []string{"v0.1.0-rc.1", "v0.1.0-beta.01"} {
			cmd := exec.CommandContext(t.Context(), ".github/scripts/package", tag, "--snapshot")
			if err := cmd.Run(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 {
				t.Fatalf("expected rejection for %s, got %v", tag, err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("expected an empty distribution directory for %s: %v, %v", tag, files, err)
			}
		}
	})
	mirror := upgradeMirror(t)
	if err := os.MkdirAll(mirror, 0700); err != nil {
		t.Fatal(err)
	}
	var tags []string
	for _, fixture := range []struct{ tag, prerelease string }{
		{"v0.1.0-alpha.9", "true"},
		{"v0.1.0-beta.1", "true"},
		{"v0.1.0-beta.2", "true"},
		{"v0.1.0", "false"},
	} {
		if !t.Run("package/"+fixture.tag, func(t *testing.T) {
			checkReleasePackage(t, fixture.tag, fixture.prerelease, mirror)
		}) {
			t.FailNow()
		}
		tags = append(tags, fixture.tag)
	}

	for i, target := range tags[1:] {
		from := previousRelease(tags, target)
		if from != tags[i] {
			t.Fatalf("expected upgrade from %s to %s, selected %q", tags[i], target, from)
		}
		t.Run(from+"_to_"+target, func(t *testing.T) {
			provider := func(tag string) upgradeProvider {
				pin := strings.TrimPrefix(tag, "v")
				return upgradeProvider{version: pin, config: exampleConfig(t, pin)}
			}
			checkUpgradeModes(t, provider(from), provider(target))
		})
	}
}

func releaseDist(t *testing.T) string {
	t.Helper()
	// GoReleaser writes to dist. Refuse an existing path and remove only our link.
	dir := t.TempDir()
	if err := os.Symlink(dir, "dist"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove("dist"); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("GITHUB_OUTPUT", filepath.Join(t.TempDir(), "outputs"))
	return dir
}

func checkReleasePackage(t *testing.T, tag, want, mirror string) {
	t.Helper()
	dir := releaseDist(t)
	t.Log(runCommand(t, ".", ".github/scripts/package", tag, "--snapshot"))
	data, err := os.ReadFile(os.Getenv("GITHUB_OUTPUT"))
	if err != nil {
		t.Fatal(err)
	}
	value, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "prerelease=")
	if !ok || value != want {
		t.Fatalf("unexpected release classification for %s: %q", tag, data)
	}
	checkReleaseCommand(t, tag, value)
	// Keep just the Linux archive in the mirror when the build directory is removed.
	archive := "terraform-provider-git_" + strings.TrimPrefix(tag, "v") + "_linux_amd64.zip"
	if err := os.Link(filepath.Join(dir, archive), filepath.Join(mirror, archive)); err != nil {
		t.Fatal(err)
	}
}

func checkReleaseCommand(t *testing.T, tag, prerelease string) {
	t.Helper()
	// Only the recording CLI is on PATH. No GitHub credentials or network are needed.
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "gh"), `#!/bin/bash
if [[ "$1" == api ]]; then echo "$GITHUB_SHA"; exit; fi
printf '%s\n' "$@"
`, 0700)
	cmd := exec.CommandContext(t.Context(), "/bin/bash", ".github/scripts/publish")
	cmd.Env = []string{"PATH=" + bin, "GITHUB_REPOSITORY=fixture/provider", "GITHUB_SHA=fixture",
		"TAG=" + tag, "PRERELEASE=" + prerelease}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("release command: %v: %s", err, out)
	}
	args := strings.Split(string(out), "\n")
	if len(args) < 3 || !slices.Equal(args[:3], []string{"release", "create", tag}) ||
		!slices.Contains(args, "--verify-tag") || !slices.Contains(args, "--prerelease="+prerelease) {
		t.Fatalf("unexpected release arguments: %q", args)
	}
}
