package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/godbus/dbus/v5"
)

// Both checkouts use the same Git email. Only the desktop session selects
// which private identity a new provider process can use.
func TestLinuxKeyring(t *testing.T) {
	config, tool := terraformFixture(t)
	remote := testBareRepository(t)
	openSSH(t, remote)
	for _, name := range []string{keyEnv, previousKeyEnv} {
		// Even an empty environment identity bypasses the local keyring.
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}

	first := enrollDevice(t, config, tool)
	second := enrollDevice(t, config, tool)
	if first.recipient == second.recipient {
		t.Fatal("independent keyrings produced the same recipient")
	}
	runCommand(t, string(second.root), "git", "remote", "set-url", "origin", "peer:state.git")
	for _, d := range []keyringDevice{first, second} {
		writeFile(t, filepath.Join(string(d.root), recipientsFile), first.recipient+second.recipient, 0600)
	}

	first.session.use(t)
	first.root.run(t, "init -input=false -no-color")
	first.root.run(t, "apply -auto-approve -no-color")
	before := first.root.run(t, "state pull")
	t.Run("unavailable keyring", func(t *testing.T) {
		refs := runCommand(t, remote, "git", "for-each-ref")
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:abstract=unavailable-"+rand.Text())
		for _, action := range []string{"public", "init"} {
			first.key(t, action, "cannot access the OS keyring")
		}
		first.root.reject(t, "plan -input=false -no-color", "cannot access the OS keyring")
		if runCommand(t, remote, "git", "for-each-ref") != refs {
			t.Fatal("unavailable keyring changed the remote")
		}
	})
	if first.key(t, "public", "") != first.recipient {
		t.Fatal("restoring access to the keyring returned a different recipient")
	}

	second.session.use(t)
	second.root.run(t, "init -input=false -no-color")
	if second.root.run(t, "state pull") != before {
		t.Fatal("second device could not read the first snapshot")
	}
	second.root.run(t, "plan -input=false -detailed-exitcode -no-color")
	second.root.run(t, "apply -replace=terraform_data.example -auto-approve -no-color")
	after := second.root.run(t, "state pull")

	first.session.use(t)
	id := func(state string) string {
		return decodeSnapshot(t, state).resource(t, "example").Instances[0].Attributes.ID
	}
	if id(before) == id(after) || first.root.run(t, "state pull") != after {
		t.Fatal("first device did not see the replacement made by the second")
	}
	first.root.run(t, "plan -input=false -detailed-exitcode -no-color")
	files := runCommand(t, remote, "git", "ls-tree", "--name-only", "state/demo")
	snapshot := runCommand(t, remote, "git", "show", "state/demo:"+stateFile)
	if files != recipientsFile+"\n"+stateFile || !strings.HasPrefix(snapshot, "age-encryption.org/v1") {
		t.Fatal("expected only an encrypted snapshot and its public recipients after unlock")
	}
}

type keyringDevice struct {
	root            cliRoot
	session         secretSession
	tool, recipient string
}

func enrollDevice(t *testing.T, config []byte, tool string) keyringDevice {
	t.Helper()
	session := newSecretSession(t)
	session.use(t)
	dir := writeRoot(t, config, "")
	runCommand(t, dir, "git", "config", "user.email", "device@example.invalid")
	d := keyringDevice{root: cliRoot(dir), session: session, tool: filepath.Join(dir, tool)}
	d.root.run(t, "init -backend=false -input=false -no-color")
	d.recipient = d.key(t, "init", "")
	d.key(t, "init", "identity already exists")
	if d.key(t, "public", "") != d.recipient {
		t.Fatal("repeated initialization changed the recipient read by a fresh process")
	}
	return d
}

func (d keyringDevice) key(t *testing.T, action, wantError string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.tool, "key", action)
	cmd.Dir = string(d.root)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	// Never put key output or daemon diagnostics in test logs.
	if wantError != "" {
		if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || len(out) != 0 || !strings.Contains(stderr.String(), wantError) {
			t.Fatalf("key %s did not reject %q safely: %v", action, wantError, err)
		}
		return ""
	}
	pub, parseErr := age.ParseHybridRecipient(strings.TrimSpace(string(out)))
	if err != nil || parseErr != nil || string(out) != pub.String()+"\n" || stderr.Len() != 0 {
		t.Fatalf("key %s must print only the public recipient: %v", action, err)
	}
	return string(out)
}

type secretSession map[string]string

func (s secretSession) use(t *testing.T) {
	t.Helper()
	for name, value := range s {
		t.Setenv(name, value)
	}
}

func newSecretSession(t *testing.T) secretSession {
	t.Helper()
	home, runtime := t.TempDir(), t.TempDir()
	session := secretSession{
		"HOME":                  home,
		"XDG_CONFIG_HOME":       filepath.Join(home, "config"),
		"XDG_CACHE_HOME":        filepath.Join(home, "cache"),
		"XDG_DATA_HOME":         filepath.Join(home, "data"),
		"XDG_RUNTIME_DIR":       runtime,
		"GNOME_KEYRING_CONTROL": runtime,
	}
	start := func(cmd *exec.Cmd) {
		t.Helper()
		// No inherited desktop session, keyring control socket or CI secrets.
		cmd.Dir = home
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		for name, value := range session {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 3 * time.Second
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Wait() })
	}

	// Use a private abstract socket so a long test path cannot truncate it.
	bus := exec.CommandContext(t.Context(), "dbus-daemon", "--session", "--nofork", "--print-address=1", "--address=unix:abstract=git-"+rand.Text())
	address, err := bus.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	start(bus)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { address.Close() })
	defer stop()
	line, err := bufio.NewReader(address).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	session["DBUS_SESSION_BUS_ADDRESS"] = strings.TrimSpace(line)
	conn, err := dbus.Connect(session["DBUS_SESSION_BUS_ADDRESS"], dbus.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	daemon := exec.CommandContext(t.Context(), "gnome-keyring-daemon", "--foreground", "--components=secrets", "--unlock", "--control-directory="+runtime)
	daemon.Stdin = strings.NewReader(rand.Text())
	start(daemon)

	// Verify the service owner without asking D-Bus to activate another daemon.
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("test keyring did not acquire the Secret Service name")
		case <-tick.C:
			var pid uint32
			call := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, "org.freedesktop.secrets")
			if err := call.Store(&pid); err == nil {
				if int(pid) != daemon.Process.Pid {
					t.Fatal("unexpected Secret Service owner")
				}
				return session
			}
		}
	}
}
