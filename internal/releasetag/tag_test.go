package releasetag

import "testing"

func TestIsPrerelease(t *testing.T) {
	for tag, want := range map[string]bool{
		"v0.1.0-alpha.9": true,
		"v0.1.0-beta.1":  true,
		"v0.1.0":         false,
		"v10.20.30":      false,
	} {
		if got, err := IsPrerelease(tag); err != nil || got != want {
			t.Errorf("IsPrerelease(%q) = %t, %v, want %t, nil", tag, got, err, want)
		}
	}
	for _, tag := range []string{
		"", "0.1.0", "refs/tags/v0.1.0", "v0", "v0.1", "v0.01.0",
		"v0.1.0-alpha", "v0.1.0-beta.01", "v0.1.0-beta.x", "v0.1.0-beta.1.2",
		"v0.1.0-rc.1", "v0.1.0+build", "v0.1.0-alpha.1+build", "v0.1.0\n",
	} {
		if _, err := IsPrerelease(tag); err == nil {
			t.Errorf("accepted unsupported tag %q", tag)
		}
	}
}
