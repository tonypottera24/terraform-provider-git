package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTerraformOpenSSH(t *testing.T) {
	config, _ := terraformFixture(t)
	for _, mode := range []string{"encrypted", "plaintext"} {
		t.Run(mode, func(t *testing.T) {
			remote := testBareRepository(t)
			openSSH(t, remote)
			hcl, public := config, ""
			if mode == "encrypted" {
				key := identity(t)
				t.Setenv(keyEnv, key.String())
				public = recipients(key)
			} else {
				t.Setenv(keyEnv, "invalid")
				hcl = plaintextConfig(config)
			}
			a := cliRoot(checkout(t, hcl, public))
			a.run(t, "apply -auto-approve")
			b := cliRoot(checkout(t, hcl, public))
			// The contender uses a separate key even while the owner is running.
			runCommand(t, string(b), "git", "remote", "set-url", "origin", "peer:state.git")
			state := a.run(t, "state pull")
			decodeSnapshot(t, state).resource(t, "example")
			if b.run(t, "state pull") != state {
				t.Fatal("second checkout read a different snapshot")
			}
			checkLockedPlan(t, remote, string(a), string(b))

			t.Run("read-only identity", func(t *testing.T) {
				t.Setenv("TEST_SSH_ID", "reader")
				checkDeniedLock(t, remote, a, state)
			})
			t.Run("protected branch", func(t *testing.T) {
				hook := filepath.Join(remote, "hooks/pre-receive")
				writeFile(t, hook, `#!/bin/sh
while read -r old new ref; do
  if [ "$ref" = refs/heads/state/demo ]; then
    exit 1
  fi
done
`, 0700)
				t.Cleanup(func() {
					if err := os.Remove(hook); err != nil {
						t.Error(err)
					}
				})
				// The same writer can still publish to a different branch.
				runCommand(t, string(b), "git", "fetch", "origin", "refs/heads/state/demo")
				runCommand(t, string(b), "git", "push", "origin", "FETCH_HEAD:refs/heads/state/other")
				checkDeniedLock(t, remote, b, state)
			})

			before := runCommand(t, remote, "git", "for-each-ref")
			tree := runCommand(t, remote, "git", "rev-parse", "state/demo^{tree}")
			t.Run("untrusted client", func(t *testing.T) {
				t.Setenv("TEST_SSH_ID", "unknown")
				a.reject(t, "state pull", "check the SSH remote")
			})
			t.Run("untrusted host", func(t *testing.T) {
				t.Setenv("TEST_SSH_HOSTS", "unknown_hosts")
				b.reject(t, "state pull", "check the SSH remote")
			})
			t.Run("disconnect before commit", func(t *testing.T) {
				interruptPush(t, remote, "prepared", lockFile, func() {
					b.reject(t, "plan -input=false -detailed-exitcode -no-color", "was not confirmed")
				})
			})
			if runCommand(t, remote, "git", "for-each-ref") != before || b.run(t, "state pull") != state {
				t.Fatal("failed SSH operations changed the branch or snapshot")
			}
			t.Run("lost acknowledgement", func(t *testing.T) {
				interruptPush(t, remote, "committed", lockFile, func() {
					b.run(t, "plan -input=false -detailed-exitcode -no-color")
				})
			})
			if runCommand(t, remote, "git", "rev-parse", "state/demo^{tree}") != tree || b.run(t, "state pull") != state {
				t.Fatal("recovery did not restore the unlocked state")
			}
			b.run(t, "plan -input=false -detailed-exitcode")

			for _, phase := range []string{"prepared", "committed"} {
				t.Run("apply "+phase, func(t *testing.T) {
					checkInterruptedApply(t, remote, hcl, public, b, phase, false)
				})
				t.Run("outage "+phase, func(t *testing.T) {
					checkInterruptedApply(t, remote, hcl, public, b, phase, true)
				})
			}
		})
	}
}

// Successful reads must not be mistaken for permission to publish a lock.
func checkDeniedLock(t *testing.T, remote string, root cliRoot, state string) {
	t.Helper()
	before := runCommand(t, remote, "git", "for-each-ref")
	if root.run(t, "state pull") != state {
		t.Fatal("read changed the snapshot")
	}
	root.run(t, "plan -input=false -lock=false -detailed-exitcode")
	root.reject(t, "plan -input=false -no-color", "was not confirmed")
	if runCommand(t, remote, "git", "for-each-ref") != before {
		t.Fatal("denied lock changed remote refs")
	}
}

// Target a change to one path, so a state write can be interrupted without
// disturbing the preceding lock. Record both sides of that ref update.
func interruptPush(t *testing.T, remote, phase, path string, run func()) (old, proposed string) {
	t.Helper()
	writeFile(t, filepath.Join(remote, "hooks/reference-transaction"), fmt.Sprintf(`#!/bin/sh
set -eu
[ "$1" = %s ] || exit 0
read -r old new ref
[ "$ref" = refs/heads/state/demo ] || exit 0
changed=$(git diff-tree -r --name-only "$old" "$new" -- %s)
[ -n "$changed" ] || exit 0
# Both the lock acquisition and the locked state write must carry the lock.
git cat-file -e "$new:%s"
set -- $SSH_CLIENT
# Block reconnects before signaling the SSH server to drop this session.
rm hooks/reference-transaction
if [ -f outage-on-drop ]; then mv outage-on-drop offline; fi
echo "$old $new" > disconnecting
mv disconnecting "drop-$2"
timeout 5 sh -c 'while test -f "$1"; do sleep 0.01; done' sh "drop-$2"
# Abort a prepared transaction. Git ignores the result after commit.
exit 1
`, phase, path, lockFile), 0700)
	run()
	marker := filepath.Join(remote, "dropped")
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("no SSH disconnect for %s at %s: %v", path, phase, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	tips := strings.Fields(string(data))
	if len(tips) != 2 {
		t.Fatal("missing interrupted ref update")
	}
	return tips[0], tips[1]
}

func checkInterruptedApply(t *testing.T, remote string, hcl []byte, public string, peer cliRoot, phase string, outage bool) {
	t.Helper()
	const branch = "state/demo"
	path := plainStateFile
	if public != "" {
		path = stateFile
	}
	before := peer.run(t, "state pull")
	original := decodeSnapshot(t, before)
	id := original.resource(t, "example").Instances[0].Attributes.ID
	start := runCommand(t, remote, "git", "rev-parse", branch)
	// Every committed case must make a distinct in-place change.
	value := t.Name()
	changed := strings.Replace(string(hcl), "hello from Git", value, 1)
	writer := cliRoot(checkout(t, []byte(changed), public))
	if outage {
		writeFile(t, filepath.Join(remote, "outage-on-drop"), "", 0600)
	}
	var diagnostic string
	held, proposed := interruptPush(t, remote, phase, path, func() {
		const apply = "apply -input=false -auto-approve -no-color"
		switch {
		case outage:
			diagnostic = writer.reject(t, apply, "cannot confirm push")
		case phase == "prepared":
			writer.reject(t, apply, "was not confirmed")
		default:
			writer.run(t, apply)
		}
	})
	if outage {
		// The writer has exited. Restore access without retrying the apply.
		if err := os.Remove(filepath.Join(remote, "offline")); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(strings.Fields(diagnostic), " "), "cannot confirm push of "+proposed) {
			t.Fatal("apply did not identify the unconfirmed commit")
		}
	}

	// Inspect the history available to the second checkout. A rejected
	// commit can still exist in the server's object database.
	runCommand(t, string(peer), "git", "fetch", "--no-tags", "origin", "refs/heads/"+branch)
	tip := runCommand(t, string(peer), "git", "rev-parse", "--verify", "FETCH_HEAD")
	runCommand(t, string(peer), "git", "merge-base", "--is-ancestor", start, tip)
	current := peer.run(t, "state pull")
	checkUpdate := func(raw, location string) uint64 {
		t.Helper()
		updated := decodeSnapshot(t, raw)
		attrs := updated.resource(t, "example").Instances[0].Attributes
		if updated.Lineage != original.Lineage || attrs.ID != id || updated.Serial <= original.Serial {
			t.Fatalf("expected unchanged lineage and resource ID with a higher serial in %s", location)
		}
		var input struct{ Value string }
		if err := json.Unmarshal(attrs.Input, &input); err != nil || input.Value != value {
			t.Fatalf("missing updated terraform_data input in %s", location)
		}
		t.Logf("serial %d -> %d in %s", original.Serial, updated.Serial, location)
		return updated.Serial
	}
	var recovered uint64
	if phase == "prepared" || outage {
		recovery, err := os.ReadFile(filepath.Join(string(writer), "errored.tfstate"))
		if err != nil {
			t.Fatal(err)
		}
		recovered = checkUpdate(string(recovery), "errored.tfstate")
	}
	writes := runCommand(t, string(peer), "git", "rev-list", start+".."+tip, "--", path)
	if phase == "prepared" {
		if writes != "" || current != before {
			t.Fatal("rejected state push changed the remote snapshot")
		}
	} else {
		if writes != proposed {
			t.Fatal("expected only the proposed state update in Git history")
		}
		if serial := checkUpdate(current, "Git"); outage && serial != recovered {
			t.Fatal("remote and recovery serials differ")
		}
		writeFile(t, filepath.Join(string(peer), "main.tf"), changed, 0600)
	}
	if outage {
		expected := held
		if phase == "committed" {
			expected = proposed
		}
		if tip != expected {
			t.Fatal("unexpected branch tip after the outage")
		}
		unlockAfterOutage(t, peer, remote, branch, held, tip)
	}
	if runCommand(t, remote, "git", "ls-tree", "--name-only", branch, "--", lockFile) != "" {
		t.Fatal("interrupted apply left a lock")
	}
	peer.run(t, "plan -input=false -detailed-exitcode -no-color")
	t.Logf("%d Git state updates", len(strings.Fields(writes)))
}

// The interrupted push records the commit under which the writer held the
// lock. Compare its lock with the one at the reviewed tip before unlocking.
func unlockAfterOutage(t *testing.T, peer cliRoot, remote, branch, held, expected string) {
	t.Helper()
	if runCommand(t, remote, "git", "rev-parse", branch) != expected {
		t.Fatal("branch changed during recovery review")
	}
	id := lockIDAt(t, string(peer), held)
	if lockIDAt(t, remote, branch) != id {
		t.Fatal("refusing to release another writer's lock")
	}
	// Keep the lock ID out of command diagnostics, including on failure.
	cmd := exec.CommandContext(t.Context(), "terraform", "force-unlock", "-force", id)
	cmd.Dir = string(peer)
	if err := cmd.Run(); err != nil {
		t.Fatalf("failed to release the stopped writer's lock: %v", err)
	}
	runCommand(t, remote, "git", "merge-base", "--is-ancestor", expected, branch)
	if runCommand(t, remote, "git", "diff-tree", "-r", "--name-only", expected, branch) != lockFile {
		t.Fatal("releasing the abandoned lock changed more than the lock file")
	}
}

// Use the same SSH URL as the other fixtures, but run the real OpenSSH client
// and server. Only the two Git commands for this repository are allowed.
func openSSH(t *testing.T, remote string) {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, key := range []string{"host", "client", "peer", "reader", "unknown"} {
		runCommand(t, dir, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "fixture", "-f", key)
	}
	// OpenSSH selects the forced command from the authenticated public key.
	var authorized strings.Builder
	for _, key := range []string{"client", "peer", "reader"} {
		pub, err := os.ReadFile(filepath.Join(dir, key+".pub"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&authorized, `restrict,command="/bin/sh \"$TEST_SSH_DIR/serve\" %s" %s`, key, pub)
	}
	writeFile(t, filepath.Join(dir, "authorized_keys"), authorized.String(), 0600)
	host, err := os.ReadFile(filepath.Join(dir, "host.pub"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "known_hosts"), "fixture "+string(host), 0600)
	writeFile(t, filepath.Join(dir, "unknown_hosts"), "", 0600)
	writeFile(t, filepath.Join(dir, "serve"), `#!/bin/sh
set -eu
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
cd "$TEST_REMOTE"
if [ "$1" = client ] && [ -f offline ]; then exit 1; fi
case "$SSH_ORIGINAL_COMMAND" in
  "git-upload-pack 'state.git'") exec git-upload-pack . ;;
  "git-receive-pack 'state.git'")
    case "$1" in
      client|peer) exec git-receive-pack . ;;
      *) exit 1 ;;
    esac ;;
  *) exit 1 ;;
esac
`, 0700)
	conf := filepath.Join(dir, "sshd_config")
	writeFile(t, conf, fmt.Sprintf(`HostKey "%s/host"
AllowUsers %s
AuthenticationMethods publickey
AuthorizedKeysFile "%s/authorized_keys"
# The parent of the private test directory can be the shared /tmp.
StrictModes no
DisableForwarding yes
PermitTTY no
PermitUserRC no
SetEnv "TEST_REMOTE=%s" "TEST_SSH_DIR=%s"
`, dir, account.Username, dir, remote, dir), 0600)
	addr := serveOpenSSH(t, conf, remote)
	writeFile(t, filepath.Join(dir, "config"), fmt.Sprintf(`Host fixture
  IdentityFile "${TEST_SSH_DIR}/${TEST_SSH_ID}"
Host peer
  IdentityFile "${TEST_SSH_DIR}/peer"
Host fixture peer
  HostName 127.0.0.1
  Port %d
  HostKeyAlias fixture
  StrictHostKeyChecking yes
  UserKnownHostsFile "${TEST_SSH_DIR}/${TEST_SSH_HOSTS}"
  GlobalKnownHostsFile /dev/null
  IdentityAgent none
  IdentitiesOnly yes
  BatchMode yes
  ConnectTimeout 5
`, addr.Port), 0600)
	t.Setenv("GIT_SSH_VARIANT", "ssh")
	t.Setenv("TEST_SSH_DIR", dir)
	t.Setenv("TEST_SSH_ID", "client")
	t.Setenv("TEST_SSH_HOSTS", "known_hosts")
	t.Setenv("GIT_SSH_COMMAND", `ssh -F "$TEST_SSH_DIR/config"`)
}

// Inetd mode keeps the ephemeral loopback port bound throughout the test and
// lets us interrupt only the session identified by the Git hook.
func serveOpenSSH(t *testing.T, conf, remote string) *net.TCPAddr {
	t.Helper()
	const sshd = "/usr/sbin/sshd"
	runCommand(t, ".", sshd, "-t", "-f", conf)
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	var servers sync.WaitGroup
	t.Cleanup(func() {
		listener.Close()
		servers.Wait()
	})
	servers.Go(func() {
		for {
			conn, err := listener.AcceptTCP()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					t.Error(err)
				}
				return
			}
			servers.Go(func() { serveSession(t, conn, sshd, conf, remote) })
		}
	})
	return listener.Addr().(*net.TCPAddr)
}

func serveSession(t *testing.T, conn *net.TCPConn, sshd, conf, remote string) {
	defer conn.Close()
	socket, err := conn.File()
	if err != nil {
		t.Error(err)
		return
	}
	defer socket.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sshd, "-i", "-e", "-f", conf)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stdin, cmd.Stdout = socket, socket
	if err := cmd.Start(); err != nil {
		t.Error(err)
		return
	}
	done := make(chan struct{})
	go func() {
		// sshd in inetd mode can exit nonzero on normal client disconnect.
		cmd.Wait()
		close(done)
	}()
	drop := filepath.Join(remote, fmt.Sprintf("drop-%d", conn.RemoteAddr().(*net.TCPAddr).Port))
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
			if _, err := os.Stat(drop); err != nil {
				continue
			}
			if err := conn.CloseWrite(); err != nil {
				t.Error(err)
			}
			if err := os.Rename(drop, filepath.Join(remote, "dropped")); err != nil {
				t.Error(err)
			}
			<-done
			return
		}
	}
}
