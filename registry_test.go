package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/semver"
)

const (
	registryAPI = "https://registry.terraform.io/v1/providers/tonypottera24/git"
	releaseRepo = "https://github.com/tonypottera24/terraform-provider-git"
)

var alphaTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+-alpha\.[0-9]+$`)

func isAlphaTag(tag string) bool {
	return alphaTag.MatchString(tag) && semver.IsValid(tag)
}

var releasePlatforms = []string{
	"darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64", "windows_amd64", "windows_arm64",
}

type publishedRelease struct {
	base, prefix string
	signer       registryKey
	digests      map[string]string
}

type registryKey struct {
	ID    string `json:"key_id"`
	Armor string `json:"ascii_armor"`
}

// Registry endpoints can become available at different times. Keep independent
// results in the run log even if the version list or a document is missing.
func TestRegistryPublication(t *testing.T) {
	tag, requested := os.LookupEnv("TF_REGISTRY_TAG")
	if !requested {
		t.Skip("set TF_REGISTRY_TAG to check a published GitHub release")
	}
	if !isAlphaTag(tag) {
		t.Fatal("expected a published tag such as v0.1.0-alpha.7")
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Fatal("direct installation requires Linux amd64")
	}
	ref := "refs/tags/" + tag
	version := strings.TrimPrefix(tag, "v")
	dir := t.TempDir()
	t.Logf("%s at %s, checked %s", tag, runCommand(t, ".", "git", "rev-parse", "--verify", ref+"^{commit}"), time.Now().UTC().Format(time.RFC3339))

	t.Run("version_list", func(t *testing.T) {
		var index struct {
			Versions []struct {
				Version   string
				Platforms []struct{ OS, Arch string }
			}
		}
		registryJSON(t, registryAPI+"/versions", &index)
		var found []string
		for _, entry := range index.Versions {
			if entry.Version == version {
				for _, p := range entry.Platforms {
					found = append(found, p.OS+"_"+p.Arch)
				}
			}
		}
		slices.Sort(found)
		if !slices.Equal(found, releasePlatforms) {
			t.Fatalf("version list does not advertise the expected six platforms for %s (found %d)", tag, len(found))
		}
	})
	t.Run("documentation", func(t *testing.T) {
		checkRegistryDocs(t, ref, version)
	})

	var release publishedRelease
	if !t.Run("signed_checksums", func(t *testing.T) {
		release = signedRelease(t, tag)
	}) {
		t.Fatal("cannot verify packages or install without trusted checksums")
	}
	t.Run("manifest", func(t *testing.T) {
		name := release.prefix + "manifest.json"
		data := publicBytes(t, release.base+name)
		if fmt.Sprintf("%x", sha256.Sum256(data)) != release.digests[name] || !bytes.Equal(data, taggedFile(t, ref, "terraform-registry-manifest.json")) {
			t.Fatal("manifest differs from the signed release or tag")
		}
	})

	// The optional native jobs receive only ZIPs from a successful verification.
	// Require an empty destination so earlier packages cannot join the artifact.
	archives := dir
	if dest := os.Getenv("TF_REGISTRY_ARCHIVES"); dest != "" {
		if err := os.Mkdir(dest, 0700); err != nil {
			t.Fatal(err)
		}
		archives = dest
	}
	for _, platform := range releasePlatforms {
		t.Run(platform, func(t *testing.T) {
			osName, arch, _ := strings.Cut(platform, "_")
			metadata := t.Run("registry", func(t *testing.T) {
				var pkg registryPackage
				registryJSON(t, registryAPI+"/"+version+"/download/"+osName+"/"+arch, &pkg)
				if err := pkg.check(platform, release); err != nil {
					t.Fatal(err)
				}
			})
			var path string
			archive := t.Run("archive", func(t *testing.T) {
				path = release.download(t, platform, archives)
			})
			if platform == "linux_amd64" {
				t.Run("direct_install", func(t *testing.T) {
					if !archive || !metadata {
						t.Skip("Linux package verification failed")
					}
					checkDirectInstall(t, path, version)
				})
			}
		})
	}
}

func signedRelease(t *testing.T, tag string) publishedRelease {
	t.Helper()
	dir := t.TempDir()
	r := publishedRelease{
		base:   releaseRepo + "/releases/download/" + tag + "/",
		prefix: "terraform-provider-git_" + strings.TrimPrefix(tag, "v") + "_",
	}
	sums := r.prefix + "SHA256SUMS"
	for _, name := range []string{sums, sums + ".sig"} {
		savePublicFile(t, r.base+name, filepath.Join(dir, name))
	}
	r.signer = verifyReleaseSignature(t, dir, sums)
	r.digests = releaseChecksums(t, filepath.Join(dir, sums), r.prefix)
	return r
}

func (r publishedRelease) download(t *testing.T, platform, dir string) string {
	t.Helper()
	name := r.prefix + platform + ".zip"
	path := filepath.Join(dir, name)
	if savePublicFile(t, r.base+name, path) != r.digests[name] {
		t.Fatal("ZIP does not match the signed checksum")
	}
	return path
}

// Only request known public endpoints. Never follow a URL provided in a
// Registry record or print response bodies or temporary redirect URLs.
func publicResponse(t *testing.T, url string) io.ReadCloser {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s failed (%T)", url, errors.Unwrap(err))
	}
	t.Logf("GET %s returned HTTP %d", url, res.StatusCode)
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		t.Fatalf("expected HTTP 200, got %d", res.StatusCode)
	}
	return res.Body
}

func publicBytes(t *testing.T, url string) []byte {
	t.Helper()
	body := publicResponse(t, url)
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("reading %s failed (%T)", url, err)
	}
	return data
}

func registryJSON(t *testing.T, url string, dest any) {
	t.Helper()
	if err := json.Unmarshal(publicBytes(t, url), dest); err != nil {
		t.Fatalf("invalid Registry response from %s (%T)", url, err)
	}
}

func savePublicFile(t *testing.T, url, path string) string {
	t.Helper()
	body := publicResponse(t, url)
	defer body.Close()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(file, hash), body)
	if closeErr := file.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatalf("download of %s failed (%T)", url, err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func taggedFile(t *testing.T, ref, path string) []byte {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", "show", ref+":"+path).Output()
	if err != nil {
		t.Fatalf("read %s from tag: %v", path, err)
	}
	return out
}

func checkRegistryDocs(t *testing.T, ref, version string) {
	var page struct {
		Version, Tag, Source string
		Docs                 []struct{ ID, Path string }
	}
	registryJSON(t, registryAPI+"/"+version, &page)
	if page.Version != version || page.Tag != "v"+version || page.Source != releaseRepo {
		t.Fatal("Registry version, tag or source repository differs")
	}
	paths := strings.Split(runCommand(t, ".", "git", "ls-tree", "-r", "--name-only", ref, "--", "docs"), "\n")
	if !slices.Contains(paths, "docs/index.md") {
		t.Fatal("missing tagged provider overview")
	}
	if len(page.Docs) != len(paths) {
		t.Errorf("expected %d tagged documents, Registry lists %d", len(paths), len(page.Docs))
	}
	ids := make(map[string]string)
	for _, doc := range page.Docs {
		ids[doc.Path] = doc.ID
	}
	documentID := regexp.MustCompile(`^[0-9]+$`)
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			id := ids[path]
			if !documentID.MatchString(id) {
				t.Fatal("missing document or invalid Registry document ID")
			}
			var doc struct {
				Data struct {
					ID         string
					Attributes struct {
						Path, Content string
						Truncated     bool
					}
				}
			}
			registryJSON(t, "https://registry.terraform.io/v2/provider-docs/"+id, &doc)
			a := doc.Data.Attributes
			if doc.Data.ID != id || a.Path != path || a.Truncated || a.Content != string(taggedFile(t, ref, path)) {
				t.Fatal("document is truncated or differs from the tag")
			}
		})
	}
}

// The trust anchor comes from the workflow checkout, never the selected tag
// or the Registry. Keep verification independent of the operator's GPG home.
func verifyReleaseSignature(t *testing.T, dir, sums string) registryKey {
	t.Helper()
	key, err := os.ReadFile(".github/release-key.asc")
	if err != nil {
		t.Fatal(err)
	}
	keyring := filepath.Join(dir, "release.gpg")
	runCommand(t, ".", "gpg", "--no-options", "--homedir", dir, "--batch", "--dearmor", "--output", keyring, ".github/release-key.asc")
	verify := exec.CommandContext(t.Context(), "gpgv", "--homedir", dir, "--keyring", keyring, "--status-fd", "1", sums+".sig", sums)
	verify.Dir = dir
	status, err := verify.Output()
	if err != nil {
		t.Fatalf("release checksum signature verification failed: %v", err)
	}
	match := regexp.MustCompile(`(?m)^\[GNUPG:\] VALIDSIG [A-F0-9]{24}([A-F0-9]{16}) `).FindSubmatch(status)
	if match == nil {
		t.Fatal("missing verified release key fingerprint")
	}
	return registryKey{ID: string(match[1]), Armor: strings.TrimSpace(string(key))}
}

func releaseChecksums(t *testing.T, path, prefix string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digests := make(map[string]string)
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) != 2 || len(fields[0]) != 64 || digests[fields[1]] != "" {
			t.Fatal("invalid or duplicate checksum entry")
		}
		digests[fields[1]] = fields[0]
	}
	if len(digests) != len(releasePlatforms)+1 || digests[prefix+"manifest.json"] == "" {
		t.Fatal("expected signed checksums for the manifest and all six ZIPs")
	}
	for _, platform := range releasePlatforms {
		if digests[prefix+platform+".zip"] == "" {
			t.Fatalf("missing signed checksum for %s", platform)
		}
	}
	return digests
}

type registryPackage struct {
	OS, Arch, Filename, Shasum string
	Download                   string `json:"download_url"`
	Sums                       string `json:"shasums_url"`
	Signature                  string `json:"shasums_signature_url"`
	SigningKeys                struct {
		Keys []registryKey `json:"gpg_public_keys"`
	} `json:"signing_keys"`
}

func (p registryPackage) check(platform string, release publishedRelease) error {
	name := release.prefix + platform + ".zip"
	sums := release.base + release.prefix + "SHA256SUMS"
	switch {
	case p.OS+"_"+p.Arch != platform || p.Filename != name || p.Download != release.base+name:
		return errors.New("unexpected platform, filename or download URL")
	case p.Sums != sums || p.Signature != sums+".sig":
		return errors.New("unexpected checksum or signature URL")
	case p.Shasum == "" || p.Shasum != release.digests[name]:
		return errors.New("Registry digest differs from signed checksum")
	}
	for _, k := range p.SigningKeys.Keys {
		if k.ID == release.signer.ID && strings.TrimSpace(k.Armor) == release.signer.Armor {
			return nil
		}
	}
	return errors.New("Registry does not advertise the verified release key")
}

func gitRequirement(version string) string {
	return fmt.Sprintf(`terraform {
  required_providers {
    git = {
      source = "tonypottera24/git"
      version = "= %s"
    }
  }
}
`, version)
}

func directCLIConfig(t *testing.T, dir string) string {
	t.Helper()
	rc := filepath.Join(dir, "terraform.rc")
	writeFile(t, rc, "provider_installation {\n  direct {}\n}\n", 0600)
	return rc
}

func checkDirectInstall(t *testing.T, archive, version string) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.tf"), gitRequirement(version), 0600)
	rc := directCLIConfig(t, dir)
	init := exec.CommandContext(t.Context(), "terraform", "init", "-backend=false", "-input=false", "-no-color")
	init.Dir = dir
	// Exclude CLI arguments, credentials, mirrors, plugin caches and inherited TF_DATA_DIR.
	init.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "PATH=" + os.Getenv("PATH"), "TF_CLI_CONFIG_FILE=" + rc, "CHECKPOINT_DISABLE=1"}
	if err := init.Run(); err != nil {
		t.Fatalf("clean direct terraform init failed for tonypottera24/git %s: %v", version, err)
	}
	checkInstalledProvider(t, dir, archive, version)
}

func checkInstalledProvider(t *testing.T, dir, archive, version string) {
	t.Helper()
	name := "terraform-provider-git_v" + version
	path := filepath.Join(dir, ".terraform", "providers", "registry.terraform.io", "tonypottera24", "git", version, "linux_amd64", name)
	installed, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer installed.Close()
	pkg, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer pkg.Close()
	binary, err := pkg.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer binary.Close()
	digest := func(reader io.Reader) []byte {
		h := sha256.New()
		if _, err := io.Copy(h, reader); err != nil {
			t.Fatal(err)
		}
		return h.Sum(nil)
	}
	if !bytes.Equal(digest(installed), digest(binary)) {
		t.Fatalf("installed Linux executable for git %s differs from the signed archive", version)
	}
}
