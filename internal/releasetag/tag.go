// Package releasetag defines the provider tags used by packaging and verification.
package releasetag

import (
	"fmt"
	"regexp"

	"golang.org/x/mod/semver"
)

var channel = regexp.MustCompile(`^-(alpha|beta)\.[0-9]+$`)

// IsPrerelease returns the GitHub prerelease flag or rejects an unsupported tag.
func IsPrerelease(tag string) (bool, error) {
	// Canonical expands short versions and strips build metadata. Either
	// change would make the tag ambiguous for Registry and archive lookups.
	pre := semver.Prerelease(tag)
	if tag == "" || semver.Canonical(tag) != tag || (pre != "" && !channel.MatchString(pre)) {
		return false, fmt.Errorf("expected vX.Y.Z, vX.Y.Z-alpha.N or vX.Y.Z-beta.N, got %q", tag)
	}
	return pre != "", nil
}
