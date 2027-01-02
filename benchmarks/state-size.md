# Git state size and repeated Terraform operations

With an 8 MiB payload, an encrypted no-change plan received **24.03 MiB**
from Git. It added only **580 B** to the remote object database. An apply
that changed one numeric output received **32.04 MiB**, sent **8.01 MiB**
and added **8.01 MiB**. A small configuration change can still require
reading and publishing a large snapshot.

These are local measurements with the [alpha.5 package](https://github.com/tonypottera24/terraform-provider-git/releases/tag/v0.1.0-alpha.5)
on Linux amd64. Treat them as a starting point for measuring your own
workload. They establish no maximum state size or hosted Git performance
guarantee.

## Results

Each row summarizes five runs. Time, traffic and Git growth are medians.
Peak RSS is the highest single-process resident memory reported across
the five runs. Payload sizes exclude Terraform metadata and encryption
overhead. The [60 individual samples](alpha.5-linux-amd64.csv) include
exact byte counts, stored blob sizes, elapsed nanoseconds and commit counts.

### No-change plan

Every plan exited 0 with `-detailed-exitcode` and added two commits,
one to lock and one to unlock. The state serial stayed unchanged.

| Payload | Mode | Seconds | Peak RSS | Received | Sent | Git growth |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 64 KiB | encrypted | 0.247 | 84.19 MiB | 207.28 KiB | 1.68 KiB | 581 B |
| 64 KiB | plaintext | 0.232 | 84.92 MiB | 150.31 KiB | 1.66 KiB | 536 B |
| 1 MiB | encrypted | 0.413 | 100.84 MiB | 3.02 MiB | 1.68 KiB | 580 B |
| 1 MiB | plaintext | 0.443 | 102.69 MiB | 2.28 MiB | 1.66 KiB | 539 B |
| 8 MiB | encrypted | 1.556 | 216.46 MiB | 24.03 MiB | 1.68 KiB | 580 B |
| 8 MiB | plaintext | 1.964 | 222.59 MiB | 18.19 MiB | 1.66 KiB | 540 B |

### Apply with one changed output

Every apply advanced the state serial and added three commits for
lock, state update and unlock. The payload and resource ID stayed fixed.

| Payload | Mode | Seconds | Peak RSS | Received | Sent | Git growth |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 64 KiB | encrypted | 0.308 | 85.55 MiB | 276.51 KiB | 69.03 KiB | 67.65 KiB |
| 64 KiB | plaintext | 0.289 | 85.11 MiB | 200.54 KiB | 2.40 KiB | 50.77 KiB |
| 1 MiB | encrypted | 0.584 | 106.55 MiB | 4.02 MiB | 1.01 MiB | 1.00 MiB |
| 1 MiB | plaintext | 0.634 | 108.34 MiB | 3.04 MiB | 2.44 KiB | 793.92 KiB |
| 8 MiB | encrypted | 2.667 | 250.55 MiB | 32.04 MiB | 8.01 MiB | 8.01 MiB |
| 8 MiB | plaintext | 3.092 | 251.54 MiB | 24.25 MiB | 2.63 KiB | 6.19 MiB |

For the 8 MiB encrypted case, the five plans and five writes together
transferred **320.41 MiB** and added **40.04 MiB** in 25 commits. The
corresponding plaintext case transferred **212.19 MiB** and added
**30.97 MiB**. Git can [send a small delta](https://git-scm.com/docs/git-pack-objects)
for nearly identical plaintext blobs even when the destination
[unpacks the push into loose objects](https://git-scm.com/docs/git-config).
Re-encrypting the snapshot changes the ciphertext.

The provider [fetches the tip](../git.go) into a temporary bare repository
for each operation on the store. A single CLI command performs several
such operations. Use the received column when estimating download volume.
Use Git growth to assess storage before repository maintenance. Plaintext
exposes all past state values to repository readers. Keep encryption
enabled when those readers must not see state.

## Method and limits

- [TestStateSize](../benchmark_linux_test.go) uses Terraform
  `1.17.0-alpha20260827`, Git 2.53.0 and Go 1.26.8 for this run. Each
  size and mode uses a new bare Git repository, two checkouts and the
  built-in `terraform_data` resource. Encrypted cases use one temporary
  age identity.
- A deterministic byte sequence is encoded with `filebase64` in a
  sensitive output. One initial apply creates the snapshot. Each of
  five rounds runs a locked plan followed by an apply that increments
  a separate revision output. A large string exercises byte volume.
  A large resource graph, other providers or different compressibility
  can change the results.
- Timing starts immediately before launching each CLI process and ends
  on exit. It includes the local transport and meter. Initialization,
  initial apply, independent reads and measurement checks are excluded.
  The [Linux maximum RSS](https://man7.org/linux/man-pages/man2/getrusage.2.html)
  reports the largest individual process in the run. Concurrent processes
  can use more memory in total.
- The [byte counter](../testdata/meter/main.go) wraps the test SSH
  transport to real local Git upload and receive processes. Sent and
  received bytes use the Terraform client's perspective and include
  Git protocol framing. SSH encryption, network latency, host quotas
  and server-side hooks are outside this measurement.
- Git growth is the change in the sum of regular file lengths under the
  bare remote's `objects/` directory. Packing and garbage collection can
  change storage costs. Filesystem allocation, refs and provider billing
  are outside this measurement.
- After each command a second checkout pulls the state and checks the
  payload, revision, resource ID, lineage and serial. The test also
  verifies that no lock file remains on the remote branch.

## Reproduce on Linux

Use the repository's [Go version](../.go-version) and
[Terraform version](../.terraform-version). Run from the repository root.
For the published build, place the verified Linux amd64 release archive
`terraform-provider-git_0.1.0-alpha.5_linux_amd64.zip` in `dist/`.
The archive used here had SHA-256
`3d32ff8839b14ffaf10113eef6b897b84d5b0f01cbb12a53824781d78a2538bd`.

```bash
set -euo pipefail
test "$(terraform version -json | jq -r .terraform_version)" = "$(cat .terraform-version)"
log=$(mktemp)
TF_ACC=1 TF_ACC_RELEASE=0.1.0-alpha.5 TF_STATE_BENCH=1 \
  go test -count=1 -v -run '^TestStateSize$' -timeout 18m . | tee "$log"
head -n 1 benchmarks/alpha.5-linux-amd64.csv
sed -n 's/.*: sample,//p' "$log"
```

For a source build, unset `TF_ACC_RELEASE` and omit it from the command.
Keep its results separate from the published archive. The benchmark
uses disposable test data and requires no Git hosting account or cloud
credentials. It is opt-in and runs outside normal CI.
