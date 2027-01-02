package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// Both checkouts use the same Git email. Only the desktop session selects
// which private identity a new provider process can use.
func TestLinuxKeyring(t *testing.T) {
	config, tool := terraformFixture(t)
	remote := testBareRepository(t)
	openSSH(t, remote)
	clearIdentityEnv(t)

	const email = "device@example.invalid"
	first := enrollDevice(t, config, tool, email, newSecretSession(t))
	second := enrollDevice(t, config, tool, email, newSecretSession(t))
	runCommand(t, string(second.root), "git", "remote", "set-url", "origin", "peer:state.git")
	checkKeyringState(t, remote, first, second, func(t *testing.T) string {
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:abstract=unavailable-"+rand.Text())
		first.key(t, "init", "cannot access the OS keyring")
		return "cannot access the OS keyring"
	})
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
