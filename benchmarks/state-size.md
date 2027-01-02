# Git state size and repeated Terraform operations

With an 8 MiB encrypted payload, the source build received **8.01 MiB**
for both a no-change plan and an apply that changed one numeric output.
The [alpha.5 package](https://github.com/tonypottera24/terraform-provider-git/releases/tag/v0.1.0-alpha.5)
received **24.03 MiB** and **32.04 MiB** respectively. A write still sent
**8.01 MiB** and added **8.01 MiB** to the remote Git object database.

These local Linux amd64 measurements cover both encryption modes. Each
row shows the median time, Git traffic and remote object growth over
five runs. Peak RSS is the highest single-process resident memory across
those runs. Payload sizes exclude Terraform metadata and encryption
overhead. Use the [method and limits](#method-and-limits) to compare the
results with your workload.

## Downloads during one lock

The source build [reuses Git objects](../store.go) while one client holds
a lock. Each read, write and unlock still checks the remote branch tip.
If it matches the last confirmed commit, the provider can read the tree
locally and verify the snapshot and lock. A different tip, a missing
branch or a failed remote check stops the operation.

In a separate diagnostic run, we matched Terraform Core trace entries
to Git transport byte counts for one encrypted 8 MiB apply. The table
shows bytes received, including protocol messages. The plan followed
the same sequence without the write.

| Terraform operation | alpha.5 | Source build |
| --- | ---: | ---: |
| `LockState` | 8,399,105 B | 8,399,339 B |
| `ReadStateBytes` | 8,399,009 B | 258 B |
| `WriteStateBytes` | 8,399,318 B | 507 B |
| `UnlockState` | 8,399,303 B | 507 B |

## Source build results

The [60 source samples](locked-objects-linux-amd64.csv) include exact
byte counts, blob sizes, elapsed nanoseconds and commits. Each plan
added two commits and left the serial unchanged. Each apply added three
commits and advanced the serial. Across five plans and five applies at
8 MiB, encrypted traffic in both directions totaled **120.16 MiB** and
plaintext traffic totaled **60.65 MiB**. Remote growth was **40.04 MiB**
and **30.97 MiB** respectively, the same as alpha.5 to two decimal places.

Elapsed time varied between runs. The 64 KiB encrypted case took longer
than the 1 MiB case in the full run. In a separate five-round check of
the 64 KiB case, median plan and apply times were 0.249 s and 0.307 s for
alpha.5 and 0.231 s and 0.264 s for the source build. The tables retain
the original samples. Peak RSS rose for some plans. Lower download volume
does not guarantee lower latency or memory use.

### No-change plan

| Payload | Mode | Seconds | Peak RSS | Received | Sent | Git growth |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 64 KiB | encrypted | 0.488 | 86.99 MiB | 69.83 KiB | 1.31 KiB | 580 B |
| 64 KiB | plaintext | 0.247 | 84.80 MiB | 50.83 KiB | 1.29 KiB | 537 B |
| 1 MiB | encrypted | 0.335 | 100.81 MiB | 1.01 MiB | 1.31 KiB | 578 B |
| 1 MiB | plaintext | 0.476 | 104.61 MiB | 778.15 KiB | 1.29 KiB | 538 B |
| 8 MiB | encrypted | 1.309 | 231.31 MiB | 8.01 MiB | 1.31 KiB | 579 B |
| 8 MiB | plaintext | 1.173 | 226.90 MiB | 6.06 MiB | 1.29 KiB | 538 B |

### Apply with one changed output

| Payload | Mode | Seconds | Peak RSS | Received | Sent | Git growth |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 64 KiB | encrypted | 0.970 | 87.62 MiB | 70.31 KiB | 68.48 KiB | 67.65 KiB |
| 64 KiB | plaintext | 0.271 | 85.99 MiB | 51.33 KiB | 1.85 KiB | 50.77 KiB |
| 1 MiB | encrypted | 0.470 | 109.31 MiB | 1.01 MiB | 1.00 MiB | 1.00 MiB |
| 1 MiB | plaintext | 0.603 | 110.21 MiB | 778.63 KiB | 1.89 KiB | 793.92 KiB |
| 8 MiB | encrypted | 2.477 | 244.37 MiB | 8.01 MiB | 8.01 MiB | 8.01 MiB |
| 8 MiB | plaintext | 1.960 | 248.60 MiB | 6.06 MiB | 2.08 KiB | 6.19 MiB |

## Alpha.5 package results

The [60 alpha.5 samples](alpha.5-linux-amd64.csv) provide the baseline.
This version fetches the tip into a new temporary bare repository for
each operation, including reads and unlocks within the same CLI command.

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

Use the received column to estimate downloads and Git growth to assess
storage before repository maintenance. Plaintext exposes all past state
values to repository readers. Keep encryption enabled when those readers
must not see state.

## Method and limits

- [TestStateSize](../benchmark_linux_test.go) uses Terraform
  `1.17.0-alpha20260827`, Git 2.53.0 and Go 1.26.8 for both builds. Each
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

To measure your checkout, run the source build separately.

```bash
set -euo pipefail
unset TF_ACC_RELEASE
log=$(mktemp)
TF_ACC=1 TF_STATE_BENCH=1 \
  go test -count=1 -v -run '^TestStateSize$' -timeout 18m . | tee "$log"
head -n 1 benchmarks/locked-objects-linux-amd64.csv
sed -n 's/.*: sample,//p' "$log"
```

The benchmark uses disposable test data and requires no Git hosting
account or cloud credentials. It runs outside normal CI. The smaller
`TestSnapshotDownloads` test checks download volume across multiple
checkpoints in the regular Linux test suite.
