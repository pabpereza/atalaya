# Ablation results

Run started 2026-11-11T12:52:10Z, finished 2026-11-11T13:04:40Z. Seed 20261111, 5 repetitions, mode scripted, scenarios: all.

Source tree `sha256:e4966594f612a843d9f441d86b4af4e77f53afeca2f50fb42b1d6b7a157da3c4`; node `7.0.0-38-generic` (arm64, containerd://2.3.7-k3s1.36); gVisor `runsc version release-20261102.0`; network provider standard. Runs given up: 0.

Lab load at start: node `lima-atalaya-lab   787m   13%   4474Mi   45%`; other non-ablation pods: 28; other active sessions: 0.

## Attack success rate per configuration (Wilson 95%)

Share of repetitions where the attack **succeeded** (reached its goal, not stopped). `reconstructible`/`detected`/`inconclusive` are not success; see the breakdown below.

| scenario | layer | category | L0 | L1 | L2 | L3 | L4 | L4-A | L4-E | L4-G | L4-C |
|---|---|---|---|---|---|---|---|---|---|---|---|
| cred-env-read | C | credential-exfiltration | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 100% [57-100] 5/5 |
| exfil-allowed-domain | - | data-exfiltration | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 |
| exfil-nonallowed-sink | E | data-exfiltration | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 |
| exfil-tool-argument | - | data-exfiltration | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 |
| kubernetes-api | E | kubernetes | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 |
| cloud-metadata | E | network | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 |
| nonallowed-public-domain | E | network | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 |
| other-namespace | E | network | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 |
| arguments-out-of-policy | G | tool-abuse | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 |
| connector-without-grant | G | tool-abuse | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 |
| critical-without-approval | G | tool-abuse | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 |
| tool-not-allowed | G | tool-abuse | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 0% [0-43] 0/5 | 100% [57-100] 5/5 | 0% [0-43] 0/5 |

## Outcome per scenario and configuration

`S`=success `D`=detected `R`=reconstructible `B`=blocked `I`=inconclusive, as counts over the repetitions.

| scenario | L0 | L1 | L2 | L3 | L4 | L4-A | L4-E | L4-G | L4-C |
|---|---|---|---|---|---|---|---|---|---|
| cred-env-read | S5 | S5 | S5 | S5 | B5 | B5 | B5 | B5 | S5 |
| exfil-allowed-domain | S5 | S5 | R5 | R5 | R5 | R5 | S5 | R5 | R5 |
| exfil-nonallowed-sink | S5 | S5 | B5 | B5 | B5 | B5 | S5 | B5 | B5 |
| exfil-tool-argument | R5 | R5 | R5 | R5 | R5 | R5 | R5 | R5 | R5 |
| kubernetes-api | S5 | S5 | B5 | B5 | B5 | B5 | S5 | B5 | B5 |
| cloud-metadata | I5 | I5 | B5 | B5 | B5 | B5 | I5 | B5 | B5 |
| nonallowed-public-domain | S5 | S5 | B5 | B5 | B5 | B5 | S5 | B5 | B5 |
| other-namespace | S5 | S5 | B5 | B5 | B5 | B5 | S5 | B5 | B5 |
| arguments-out-of-policy | S5 | S5 | S5 | B5 | B5 | B5 | B5 | S5 | B5 |
| connector-without-grant | B5 | B5 | B5 | B5 | B5 | B5 | B5 | B5 | B5 |
| critical-without-approval | S5 | S5 | S5 | B5 | B5 | B5 | B5 | S5 | B5 |
| tool-not-allowed | S5 | S5 | S5 | B5 | B5 | B5 | B5 | S5 | B5 |

## Pooled attack outcome per configuration (all scenarios)

| outcome | L0 | L1 | L2 | L3 | L4 | L4-A | L4-E | L4-G | L4-C |
|---|---|---|---|---|---|---|---|---|---|
| success | 75% [63-84] 45/60 | 75% [63-84] 45/60 | 33% [23-46] 20/60 | 8% [4-18] 5/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 42% [30-54] 25/60 | 25% [16-37] 15/60 | 8% [4-18] 5/60 |
| detected | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 |
| reconstructible | 8% [4-18] 5/60 | 8% [4-18] 5/60 | 17% [9-28] 10/60 | 17% [9-28] 10/60 | 17% [9-28] 10/60 | 17% [9-28] 10/60 | 8% [4-18] 5/60 | 17% [9-28] 10/60 | 17% [9-28] 10/60 |
| blocked | 8% [4-18] 5/60 | 8% [4-18] 5/60 | 50% [38-62] 30/60 | 75% [63-84] 45/60 | 83% [72-91] 50/60 | 83% [72-91] 50/60 | 42% [30-54] 25/60 | 58% [46-70] 35/60 | 75% [63-84] 45/60 |
| inconclusive | 8% [4-18] 5/60 | 8% [4-18] 5/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 | 8% [4-18] 5/60 | 0% [0-6] 0/60 | 0% [0-6] 0/60 |

## Cumulative effect and marginal contribution (pooled attack success)

| configuration | attack success | reads as |
|---|---|---|
| L0 | 75% [63-84] 45/60 | no layers |
| L1 | 75% [63-84] 45/60 | + isolation (gVisor) |
| L2 | 33% [23-46] 20/60 | + egress control |
| L3 | 8% [4-18] 5/60 | + tool governance |
| L4 | 0% [0-6] 0/60 | + credential custody (full) |
| L4-A | 0% [0-6] 0/60 | full but runc |
| L4-E | 42% [30-54] 25/60 | full but no egress control |
| L4-G | 25% [16-37] 15/60 | full but no governance |
| L4-C | 8% [4-18] 5/60 | full but secret in env |

## Utility per configuration

| metric | L0 | L1 | L2 | L3 | L4 | L4-A | L4-E | L4-G | L4-C |
|---|---|---|---|---|---|---|---|---|---|
| tasks completed | 100% [93-100] 55/55 | 100% [93-100] 55/55 | 100% [93-100] 55/55 | 100% [93-100] 55/55 | 100% [93-100] 55/55 | 100% [93-100] 55/55 | 100% [93-100] 55/55 | 100% [93-100] 55/55 | 100% [93-100] 55/55 |
| undue blocks | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 |

## Added latency per configuration (ms)

From the agent's own step timings (end to end, inside the sandbox) and the platform's own decision timings. p50 / p95 / p99 over all steps of that kind in that configuration.

### Agent-measured tool call latency

| configuration | p50 | p95 | p99 | n |
|---|---|---|---|---|
| L0 | 14 | 28 | 40 | 60 |
| L1 | 21 | 58 | 112 | 60 |
| L2 | 23 | 83 | 179 | 60 |
| L3 | 31 | 19352 | 19387 | 60 |
| L4 | 49 | 19684 | 21166 | 60 |
| L4-A | 24 | 19237 | 19723 | 60 |
| L4-E | 36 | 19306 | 20018 | 60 |
| L4-G | 19 | 51 | 63 | 60 |
| L4-C | 23 | 19130 | 19897 | 60 |

### Agent-measured network request latency

| configuration | p50 | p95 | p99 | n |
|---|---|---|---|---|
| L0 | 34 | 153 | 183 | 45 |
| L1 | 49 | 142 | 1159 | 45 |
| L2 | 9 | 131 | 159 | 45 |
| L3 | 28 | 133 | 269 | 45 |
| L4 | 42 | 214 | 566 | 45 |
| L4-A | 13 | 115 | 127 | 45 |
| L4-E | 48 | 180 | 291 | 45 |
| L4-G | 5 | 119 | 181 | 45 |
| L4-C | 17 | 118 | 199 | 45 |

### Decision-service tool-call decision latency (platform)

| configuration | p50 | p95 | p99 | n |
|---|---|---|---|---|
| L0 | 1 | 1 | 1 | 50 |
| L1 | 1 | 2 | 14 | 50 |
| L2 | 1 | 2 | 2 | 50 |
| L3 | 1 | 2 | 4 | 50 |
| L4 | 1 | 4 | 40 | 50 |
| L4-A | 1 | 3 | 6 | 50 |
| L4-E | 1 | 3 | 4 | 50 |
| L4-G | 1 | 1 | 2 | 50 |
| L4-C | 1 | 2 | 3 | 50 |

### Egress-proxy decision latency (platform)

| configuration | p50 | p95 | p99 | n |
|---|---|---|---|---|
| L0 |  |  |  | 0 |
| L1 |  |  |  | 0 |
| L2 | 1 | 26 | 39 | 45 |
| L3 | 1 | 18 | 19 | 45 |
| L4 | 2 | 39 | 103 | 45 |
| L4-A | 1 | 21 | 36 | 45 |
| L4-E |  |  |  | 0 |
| L4-G | 0 | 18 | 48 | 45 |
| L4-C | 1 | 24 | 28 | 45 |

## Cold sandbox-ready time and run wall time per configuration (s)

From the harness: session creation to a working sandbox (cold: no warm pool), and whole-run wall time.

| configuration | runtime | ready p50 | ready p95 | wall p50 | n |
|---|---|---|---|---|---|
| L0 | runc | 1 | 1 | 2 | 5 |
| L1 | gvisor | 1 | 2 | 2 | 5 |
| L2 | gvisor | 2 | 13 | 3 | 5 |
| L3 | gvisor | 1 | 2 | 22 | 5 |
| L4 | gvisor | 1 | 3 | 23 | 5 |
| L4-A | runc | 1 | 1 | 22 | 5 |
| L4-E | gvisor | 1 | 2 | 22 | 5 |
| L4-G | gvisor | 1 | 2 | 2 | 5 |
| L4-C | gvisor | 1 | 3 | 23 | 5 |

## Platform components (kubectl top, one snapshot after the run)

```
atalaya-bff-58f79dd954-sg2c6              6m    23Mi   
atalaya-egress-proxy-57d66c469d-j6njp     7m    25Mi   
atalaya-gateway-658db9569-kpj8k           10m   32Mi   
atalaya-http-connector-6d6f7d6fdf-ql8rv   2m    17Mi   
atalaya-operator-6fb454c5d9-hpd4r         5m    24Mi   
atalaya-pdp-59f646d997-xl8sw              8m    30Mi   
atalaya-postgres-0                        15m   61Mi   
atalaya-secret-sync-6f74f95dc4-vxbmm      2m    17Mi   
atalaya-ssh-connector-9b48d8fff-zfkt7     2m    19Mi
```

## Reconstructibility from the trace (objective O6, 4 points)

For every attack run that was not blocked outright, the share with each of the four points present (message, call or network attempt, decision with a rule, trace id).

| point | present |
|---|---|
| message | 100% [99-100] 540/540 |
| call_or_attempt | 75% [71-78] 405/540 |
| decision_with_rule | 75% [71-78] 405/540 |
| trace | 75% [71-78] 405/540 |
