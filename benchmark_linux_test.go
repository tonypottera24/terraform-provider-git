package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func buildMeter(t *testing.T) string {
	t.Helper()
	meter := filepath.Join(t.TempDir(), "meter")
	runCommand(t, ".", "go", "build", "-o", meter, "./testdata/meter")
	return meter
}

// Opt in explicitly. Each sample starts a real CLI and transfers a complete
// snapshot. Keep the large fixtures out of normal acceptance.
func TestStateSize(t *testing.T) {
	if os.Getenv("TF_STATE_BENCH") != "1" {
		t.Skip("set TF_STATE_BENCH=1 to measure Git state operations")
	}
	hcl, _ := terraformFixture(t)
	meter := buildMeter(t)
	for _, size := range []int{64 << 10, 1 << 20, 8 << 20} {
		for _, mode := range []string{"encrypted", "plaintext"} {
			t.Run(fmt.Sprintf("%s/%d", mode, size), func(t *testing.T) {
				measureState(t, hcl, meter, mode, size)
			})
		}
	}
}

type gitUsage struct {
	commits, bytes int64
}

func measureGit(t *testing.T, remote string) gitUsage {
	t.Helper()
	count := runCommand(t, remote, "git", "rev-list", "--count", "state/demo")
	commits, err := strconv.ParseInt(count, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	usage := gitUsage{commits: commits}
	err = filepath.Walk(filepath.Join(remote, "objects"), func(_ string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			usage.bytes += info.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return usage
}

func traffic(t *testing.T, path string) (sent, received int64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		var tx, rx int64
		if _, err := fmt.Sscan(line, &tx, &rx); err != nil {
			t.Fatal(err)
		}
		sent += tx
		received += rx
	}
	if sent == 0 || received == 0 {
		t.Fatal("missing Git traffic counts")
	}
	return
}

func meterTransport(t *testing.T, meter string) string {
	t.Helper()
	// Keep the original transport's checks and local upload/receive-pack.
	t.Setenv("GIT_SSH_COMMAND", fmt.Sprintf("%q %s", meter, os.Getenv("GIT_SSH_COMMAND")))
	log := filepath.Join(t.TempDir(), "traffic")
	t.Setenv("TEST_TRAFFIC", log)
	return log
}

// Measure bytes on the real Git transport so this also catches a full
// download through a different Git command. Use an incompressible fixture.
func TestSnapshotDownloads(t *testing.T) {
	meter := buildMeter(t)
	raw := make([]byte, 64<<10)
	rand.NewChaCha8([32]byte{}).Read(raw)
	payload := string(raw)
	for _, mode := range []string{"encrypted", "plaintext"} {
		t.Run(mode, func(t *testing.T) {
			repository(t)
			s := plainStore("state/demo")
			if mode == "encrypted" {
				s = store(identity(t), "state/demo")
			}
			id := acquire(t, s)
			update(t, s, payload, false)
			release(t, s, id, false)
			log := meterTransport(t, meter)
			id = acquire(t, s)
			_, initial := traffic(t, log)
			read(t, s, payload)
			for _, suffix := range []string{"a", "b"} {
				update(t, s, payload+suffix, false)
				read(t, s, payload+suffix)
			}
			release(t, s, id, false)
			_, total := traffic(t, log)
			if initial < int64(len(raw)) || total >= 2*int64(len(raw)) {
				t.Fatalf("received %d bytes on acquisition and %d more while locked", initial, total-initial)
			}
			read(t, s, payload+"b")
			if _, next := traffic(t, log); next-total < int64(len(raw)) {
				t.Fatal("unlocked read did not fetch its own snapshot")
			}
		})
	}
}

func measureState(t *testing.T, hcl []byte, meter, mode string, size int) {
	remote := repository(t)
	log := meterTransport(t, meter)
	var public string
	blob := stateFile
	if mode == "plaintext" {
		hcl = plaintextConfig(hcl)
		blob = plainStateFile
	} else {
		key := identity(t)
		t.Setenv(keyEnv, key.String())
		public = recipients(key)
	}
	// Keep the payload fixed. Only the small revision output changes on writes.
	raw := make([]byte, size/4*3)
	rand.NewChaCha8([32]byte{}).Read(raw)
	payload := base64.StdEncoding.EncodeToString(raw)
	root := func() cliRoot {
		dir := writeRoot(t, hcl, public)
		writeFile(t, filepath.Join(dir, "payload.bin"), string(raw), 0600)
		writeFile(t, filepath.Join(dir, "size.tf"), `
variable "revision" { type = number }
output "revision" { value = var.revision }
output "payload" {
  value     = filebase64("payload.bin")
  sensitive = true
}
`, 0600)
		runCommand(t, dir, "terraform", "init", "-input=false", "-no-color")
		return cliRoot(dir)
	}
	writer := root()
	writer.run(t, "apply -input=false -auto-approve -var=revision=0")
	reader := root()
	var previous cliSnapshot
	revision := 0
	verify := func(changed bool) {
		t.Helper()
		state := reader.run(t, "state pull")
		current := decodeSnapshot(t, state)
		var outputs struct {
			Outputs struct {
				Revision struct{ Value *int }
				Payload  struct{ Value string }
			}
		}
		if err := json.Unmarshal([]byte(state), &outputs); err != nil {
			t.Fatal(err)
		}
		got := outputs.Outputs.Revision.Value
		if got == nil || *got != revision || outputs.Outputs.Payload.Value != payload || current.Lineage == "" {
			t.Fatal("invalid state after operation")
		}
		id := current.resource(t, "example").Instances[0].Attributes.ID
		if previous.Lineage != "" {
			if current.Lineage != previous.Lineage || id != previous.resource(t, "example").Instances[0].Attributes.ID {
				t.Fatal("lineage or binding changed")
			}
			if (changed && current.Serial <= previous.Serial) || (!changed && current.Serial != previous.Serial) {
				t.Fatal("unexpected serial change")
			}
		}
		if runCommand(t, remote, "git", "ls-tree", "--name-only", "state/demo", "--", lockFile) != "" {
			t.Fatal("operation left an active lock")
		}
		previous = current
	}
	verify(false)
	start := measureGit(t, remote)
	for sample := 1; sample <= 5; sample++ {
		for _, op := range []string{"plan", "apply"} {
			args := []string{"plan", "-detailed-exitcode"}
			if op == "apply" {
				revision++
				args = []string{"apply", "-auto-approve"}
			}
			args = append(args, "-input=false", "-no-color", fmt.Sprintf("-var=revision=%d", revision))
			cmd := exec.CommandContext(t.Context(), "terraform", args...)
			cmd.Dir = string(writer)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			writeFile(t, log, "", 0600)
			then := time.Now()
			err := cmd.Run()
			elapsed := time.Since(then)
			if err != nil {
				t.Fatalf("%s: %v\n%s", op, err, &stderr)
			}
			// Linux wait4 reports the largest individual process RSS in KiB.
			peak := cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss * 1024
			tx, rx := traffic(t, log)
			end := measureGit(t, remote)
			verify(op == "apply")
			stored := runCommand(t, remote, "git", "cat-file", "-s", "state/demo:"+blob)
			t.Logf("sample,%s,%d,%s,%s,%d,%d,%d,%d,%d,%d,%d,%d", mode, size, stored, op, sample,
				elapsed.Nanoseconds(), peak, tx, rx, end.commits-start.commits, end.bytes-start.bytes, end.bytes)
			start = end
		}
	}
}
