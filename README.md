# OTA Rollout

A controller that rolls firmware out to a fleet of always-on devices in staged waves (1% canary → 10% → 50% → 100%), compares each wave's health against a holdout control cohort, and automatically halts and rolls back when the new build makes things worse. A simulator provides a fleet of 3,000 devices and some deliberately bad firmware for the gates to catch.

![CI](https://github.com/wallaceandrew9331-create/ota-rollout/actions/workflows/ci.yml/badge.svg)

**Results from real runs (3,000 simulated devices, 45 s soak per wave):** a good build reached the whole fleet in **4 m 23 s**, and it finished even though the leader controller was SIGKILLed partway through. Each bad build was stopped at the canary, so only **28 of ~2,920 devices** got it, and every one of those that could still talk was **rolled back automatically within 9–12 s**. The 3 devices bricked by 2.1.0 couldn't be. Numbers and details are [below](#results).

![Dashboard during a rollout](docs/dashboard-rollout.jpg)

## Architecture

```mermaid
flowchart LR
    subgraph Fleet [fleet-sim · Go]
        S1[shard: 250 devices] & S2[shard] & SN[... 12 shards]
    end
    Fleet -- "POST /v1/checkins (batched)<br/>version + crash/error/op counters" --> LB{{Service}}
    LB -- desired version --> Fleet
    LB --> C1[controller replica A<br/>leader: runs reconciler]
    LB --> C2[controller replica B<br/>follower: API + check-ins]
    C1 & C2 <--> DB[(Postgres<br/>rollouts · waves · assignments<br/>devices · events)]
    C1 -. Lease / advisory lock .- C2
    UI[dashboard · React + TS] -- REST via nginx --> LB
    C1 & C2 -- /metrics --> P[Prometheus]
```

| Component | Stack | Responsibility |
|---|---|---|
| `controller/` | Go, pgx, client-go, Prometheus | Rollout state machine persisted in Postgres; health gates; REST API; device check-in endpoint; leader election (Kubernetes Lease or Postgres advisory lock). |
| `fleet-sim/` | Go | N devices with A/B firmware slots. Each one downloads, reboots, and reports crash/error/op counters, with background noise from random crashes and link dropouts. Bad builds: **2.0.0** reboot-loops on hardware rev B (~30 % of devices), **2.1.0** bricks 15 % of devices on install, **2.2.0** raises the error rate from 1 % to 12 %. |
| `dashboard/` | React 18, TypeScript, Vite | Wave timeline, per-device fleet grid in rollout order, live gate table (wave vs holdout with p-values), per-wave verdicts, event log, pause/resume/abort. |
| `deploy/` | Docker Compose, Helm, kind | Compose for a quick start, plus a Helm chart for a 3-node kind cluster with 2 controller replicas, probes, resource limits, a PDB and least-privilege RBAC. |

### Rollout lifecycle

```mermaid
stateDiagram-v2
    direction LR
    [*] --> running
    running --> paused: operator
    paused --> running: operator
    running --> rolling_back: gate breach / install failures / abort
    paused --> rolling_back: gate breach (safety ignores pause) / abort
    rolling_back --> rolled_back: every reachable device recovered, or timeout
    running --> completed: last wave passed
```

Each wave goes `pending → deploying → soaking → passed` (or `failed`). In **deploying**, the wave's devices are told the new version, and the controller waits until 97 % of the devices it reached have installed. In **soaking**, both the wave and the holdout get their counters baselined at the same moment, and the gate runs every second for the soak window. The last "wave" releases the holdout itself and has no gate, because nothing is left to compare against.

## Quick start

Requires Docker.

```bash
docker compose up --build
```

- Dashboard: http://localhost:8085. Start a rollout to `1.1.0` (good) or `2.0.0` / `2.1.0` / `2.2.0` (bad).
- API: `curl -XPOST localhost:8085/api/rollouts -d '{"target_version":"2.0.0"}'`
- Leader failover: `docker kill <leader id shown in the dashboard header>`
- Prometheus: `docker compose --profile metrics up` → http://localhost:9095

Smaller or faster runs: `DEVICES=1000 SOAK=20s docker compose up --build`.

### Kubernetes on kind

Requires Docker, `kubectl`, [kind](https://kind.sigs.k8s.io/) and [Helm](https://helm.sh/). Binaries can also go in a git-ignored `.tools/` folder.

```bash
make kind-up      # 3-node cluster, builds + loads images, helm install → http://localhost:8086
make smoke-kind   # good rollout completes, bad one rolls back, leader pod deletion moves the Lease
make kind-down
```

### Tests

```bash
cd controller && go test -race ./...    # integration tests also need TEST_DATABASE_URL (see Makefile)
cd fleet-sim && go test -race ./...
cd dashboard && npm test
```

No local Go? `./scripts/go.sh controller test ./...` runs the toolchain in Docker.

What's covered:

- **State machine:** table-driven tests of every transition. Bad firmware must halt even while paused. One test kills the controller at *every* step of a rollout and checks that resuming from the persisted snapshot gives exactly the same action sequence as an uninterrupted run.
- **Gate:** hand-computed z-scores and Fisher exact p-values; the minimum-effect and ceiling rules.
- **Postgres integration** (CI runs these against a real database):
  - good, crash-looping and bricking firmware end to end;
  - a controller restart mid-rollout;
  - **split brain**, where two reconcilers drive the same rollout concurrently and every transition must still apply exactly once;
  - pause/abort, and a rollback that is recorded late;
  - advisory-lock failover.
- **CI** (`.github/workflows/ci.yml`): gofmt, vet, golangci-lint and race tests for both Go modules; dashboard typecheck, tests and build; `helm lint`; and a **kind smoke test** that installs the chart, runs a good and a bad rollout, and deletes the leader pod.

## Results

All runs used Docker Compose: 3,000 devices checking in every 2 s in batches of 250, 2 controller replicas, 45 s soak, holdout = 5 % (≈147 devices). Times come from the controller's event log.

### Good build: 1.3.0, leader killed mid-rollout

| Wave | Devices | Install phase | Soak verdict (wave vs holdout) |
|---|---|---|---|
| 1 % | 28 | 16 s | loops 0 % vs 0 %, lost 0 % vs 1.4 %, errors 0.83 % vs 0.98 % |
| 10 % | 250 | 15 s | loops 0 % vs 0 %, lost 0 % vs 1.4 %, errors 1.00 % vs 1.00 % |
| 50 % | 1,110 | 16 s ⚡ | loops 0 % vs 0 %, lost 0.8 % vs 0.7 %, errors 1.00 % vs 1.10 % |
| 100 % | 1,387 | 16 s | loops 0 % vs 0 %, lost 1.5 % vs 1.4 %, errors 0.99 % vs 0.98 % |
| holdout | 147 | 15 s | (no gate) |

- Total **4 m 23 s**, ending with 2,921 of 3,000 devices on 1.3.0. The rest were offline when the rollout was planned (see roadmap).
- ⚡ The leader was `docker kill`ed 5 s into wave 2's install phase. The other replica took the advisory lock and was reconciling **0.81 s later**, and the rollout finished with every transition logged exactly once. In a second run the leader was killed mid-soak: the soak clock carried over (started by the old leader, passed by the new one 45.5 s later), because it lives in the database rather than in the process.
- Check-in path: 1,500 device reports/s across both replicas. Persisting a 250-device batch (one `unnest` upsert plus one assignment update) took 14.6 ms on average, with 98 % under 32 ms.

### Bad builds: all stopped at the 1 % canary

| Build | What it does | Halted | Why | Rolled back |
|---|---|---|---|---|
| 2.0.0 | reboot loop on hw rev B | 13 s into soak (28 s after wave start) | reboot loops **14.3 % vs 0.0 %**, Fisher p = 0.00054 | 28/28 (27 in 12 s, 1 straggler when it reconnected) |
| 2.1.0 | bricks 15 % on install | 19 s after wave start, before soak | install failures **3/28 = 10.7 %** > 10 % | 25/28; 3 bricked devices unreachable |
| 2.2.0 | error rate 1 % → 12 % | 1 s into soak | error rate **10.6 % vs 1.0 %**, p = 0.00081 | 28/28 in 9 s |

Rolling back a crash-looping device is fast because of A/B slots. The previous build is still in the inactive slot, so a rollback is a reboot rather than a download, and it fits between crashes.

![Dashboard after a halted rollout](docs/dashboard-halted.jpg)

### What the runs taught me (and what changed because of them)

1. **The z-test lied about small canaries.** On the first crash-loop run the gate halted on **2/29 vs 0/149** with z = 3.2. The decision was right, but the evidence didn't support it: with zero control events the normal approximation is badly overconfident, and Fisher's exact p for that table is 0.026, not 0.0007. The gate now uses Fisher's exact test whenever an expected cell count is below 5. On the next run it halted at 4/28 (p = 0.00054), 13 s into the soak.
2. **A canary can't see everything.** A 15 % brick rate in 28 devices is only *likely* to show up. On one run the canary passed with 2/29 bricked (6.9 %, not significant), and the 10 % wave caught it instead (37/251 install failures), which stranded about 40 devices. On the recorded run the canary caught it. The binomial math says a 28-device canary trips the 10 % install-failure ceiling about **80 %** of the time when 15 % of devices brick. This is the core tradeoff of canary size: a bigger canary detects more, and also exposes more devices when the build is bad.
3. **Waiting for stragglers dominated rollout time.** The first good run took 6 m 23 s because each wave sat for the full 45 s install timeout, waiting on a handful of devices that dropped off mid-download. Now soak starts at a 97 % install quorum, while stragglers keep installing and still count in the treatment cohort. The next good run took 4 m 23 s.
4. **"Offline" is not "failed".** A device that went silent *after* it received the update counts as an install failure. A device that never checked in after it was assigned never saw the update, so it is excluded from the failure rate (otherwise 3 random dropouts in a 28-device canary would halt a good build). It also gets one lost-contact window of grace, a bug the bricking integration test caught: right after a wave started, *every* device looked "never reached", and the wave skipped straight to soak.

## Design decisions and tradeoffs

**Compare against a control cohort, not a fixed threshold.** Fleets are noisy: links drop, devices crash for reasons unrelated to firmware, and error rates drift with load and time of day. A fixed "halt if error rate > 2 %" either fires on a bad network day or misses a real regression on a good one. The controller holds back a random **holdout** (5 %, at least 100 devices), keeps it on the old firmware until every wave has passed, and evaluates each wave *against the holdout over the same window*. The window starts when both cohorts' counters are baselined in the same transaction, so background noise affects both cohorts equally and cancels out.

**Three rules per metric.** A metric breaches when any of these holds:
- **Ceiling:** the wave's rate reaches an absolute ceiling, for example 25 % of devices reboot-looping. This works even with too few devices for a significance test.
- **Regression:** the wave is worse than control by at least a **minimum effect** (5 pp for loops, 3 pp lost contact, 2 pp errors) **and** the difference is significant (one-sided p ≤ 0.00135, i.e. z ≥ 3). Fisher's exact test is used for small counts.
- The minimum effect matters at scale. With 400k operations, 1.9 % vs 1.3 % is wildly "significant" and operationally irrelevant.

**Count every device that was told to update (intent-to-treat).** The treatment cohort is every device assigned to the wave, not just those that reported a successful install. Counting only successful installs hides exactly the devices the update bricked.

**The gate runs continuously, at a strict threshold.** Each soaking wave is checked every second, so a 12 % error rate is caught in 1 s rather than at the end of a 45 s soak. Re-testing the same accumulating data inflates the false-positive rate. The strict threshold (p ≤ 0.00135) plus the minimum effect keeps that in check, and a proper sequential test (SPRT / always-valid p-values) is on the roadmap.

**Safety beats pause.** Pausing stops *progress*: no new wave starts and no soak can pass. The gates keep running, and a breach still halts and rolls back a paused rollout. An operator pausing to investigate should never block an automatic rollback.

**State in Postgres; the controller is a pure function of it.** `Decide(snapshot) → action` has no hidden state. Soak timers, install timeouts and lost-contact windows all use the *database clock* (`clock_timestamp()`), so replicas with skewed clocks agree on elapsed time, and a restarted or newly elected controller resumes exactly where the old one stopped. Device membership per wave is fixed at creation, by ranking devices on `md5(rollout_id:device_id)`. Each rollout therefore gets a different random canary, and re-running "start wave 2" always selects the same devices.

**Idempotent, fenced transitions.** Each transition is one transaction that begins with `UPDATE rollouts SET rev = rev + 1 WHERE id = $1 AND rev = $snapshot_rev AND state = $snapshot_state`. If anything changed the rollout since the snapshot was read, the CAS matches zero rows, the transaction rolls back, and the reconciler re-reads and decides again. That covers an operator pausing, and a second replica that briefly thinks it leads. Every statement after the CAS also carries a state predicate (`WHERE state = 'pending'`), so replaying a transition after an ambiguous commit (a timeout where the commit actually succeeded) does nothing.

**Leader election is a performance optimisation; the CAS is the correctness guarantee.** Two replicas run for availability. Both serve check-ins and the API, and only the leader runs the reconciler. Leases are not perfect mutexes: a leader that stalls in a GC pause or behind a network partition can act after its lease has expired. Here that window is harmless, because a stale leader's transitions fail the CAS. `TestSplitBrainAppliesEachTransitionOnce` runs two reconcilers flat out against the same rollout and checks that each transition is applied exactly once. Two backends are available:
- **Kubernetes Lease** (client-go `leaderelection`, `ReleaseOnCancel`): a graceful pod delete handed over in ~1–4 s, and a SIGKILLed leader in **16 s** (the 15 s lease duration plus a retry) on kind.
- **Postgres session advisory lock**, used for Compose and local runs: a killed process's TCP connection closes, Postgres releases the lock, and a follower takes it in **~1 s**.
- Identities are unique per *process* (pod name + random suffix). Otherwise a container restarted in place would "renew" the dead process's lease as if nothing had happened, which I hit while testing on kind.

**What happens on partial failure.**
- *Controller dies mid-transition:* the transaction either committed or it didn't, and the next leader re-reads and continues.
- *Controller dies between transitions:* nothing is lost, because timers live in the database.
- *A check-in batch fails* (deadlock, DB blip): the controller returns 503, the devices keep their state and retry on their next interval, and the only cost is staleness. Row locks are taken in device-id order in both the check-in path and the reconciler, to avoid deadlocks.
- *Postgres is down:* `/readyz` fails, so the replicas drop out of the Service, and devices keep running whatever they have. A rollout can stall but can never advance without the database.
- *Devices unreachable during rollback:* the rollback finishes once every *reachable* device has recovered (or after a timeout). Stragglers still carry the old desired version and are recorded as recovered whenever they reconnect.

**Batched check-ins.** Devices report through shard-level batches of 250, which stand in for a ground gateway. One `INSERT … SELECT FROM unnest(...) ON CONFLICT DO UPDATE` per batch is far cheaper than 1,500 single-row upserts per second. Devices report cumulative counters, and the controller computes deltas against per-assignment baselines, so the database needs no time-series table and lost reports lose freshness, not data.

**One active rollout at a time.** A partial unique index (`WHERE state IN ('running','paused','rolling_back')`) enforces it. Concurrent rollouts to disjoint device sets are possible but complicate "what should this device run" and the choice of control cohort, and a single fleet-wide firmware train is common in practice.

## API

| Method | Path | |
|---|---|---|
| `POST` | `/api/rollouts` | `{"target_version": "1.1.0", "waves": [1,10,50,100], "soak_seconds": 45, "gate": {...}}`. Only the version is required. |
| `GET` | `/api/rollouts`, `/api/rollouts/{id}`, `/api/rollouts/{id}/events` | List, live detail (waves, live gate, fleet grid), event log |
| `POST` | `/api/rollouts/{id}/pause` · `resume` · `abort` | `abort` halts and rolls back |
| `GET` | `/api/fleet` | Version distribution and current leader |
| `POST` | `/v1/checkins` | Device reports in, desired versions out |
| `GET` | `/healthz`, `/readyz`, `/metrics` | Liveness, readiness (DB reachable), Prometheus |

Metrics include `ota_transitions_total{action}`, `ota_cas_conflicts_total`, `ota_leader`, `ota_gate_z{metric}`, `ota_gate_delta{metric}`, `ota_checkin_batch_seconds` and `ota_reconcile_seconds`.

## Roadmap

- [ ] Sequential testing (SPRT or always-valid p-values) instead of a strict fixed threshold re-checked every second
- [ ] Adaptive waves: if the canary's metrics land in "watch", make the next wave smaller instead of 10×
- [ ] Straggler sweep: offer the build to devices that were offline when the rollout was planned
- [ ] Targeting by hardware revision or region, with per-segment gates (the 2.0.0 regression only hit rev B)
- [ ] Bootloader-side A/B fallback in the simulator, so a "bricked" device can recover itself after N failed boots
- [ ] Grafana dashboard provisioned from `/metrics`; alert on `ota_cas_conflicts_total` rising, since it means two leaders
- [ ] Load test the check-in path past 10k devices and profile the upsert
