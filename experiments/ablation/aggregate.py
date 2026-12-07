#!/usr/bin/env python3
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
# Aggregates one ablation run (runs.jsonl) into the tables of section 8.5 of the report, with
# Wilson 95% intervals: attack outcome per configuration, utility and undue blocks, the
# marginal contribution of each layer (L4 vs L4-X) and the cumulative effect (L0..L4), the
# latencies the agent and the platform measured per tool call and per network request
# (p50/p95/p99), and the cold sandbox-ready time. Output: tables.md and several .csv.
#
#   aggregate.py --out results/2026-11-11        # the directory with runs.jsonl
#
# Nothing is invented. Every number is counted from the JSONL a real run wrote; a cell with
# no data is left empty. Only successful attempts contribute attack and task outcomes;
# infrastructure failures are reported apart.
import argparse
import json
import math
import os
from collections import defaultdict

ORDER = ["L0", "L1", "L2", "L3", "L4", "L4-A", "L4-E", "L4-G", "L4-C"]
CLASSES = ["success", "detected", "reconstructible", "blocked", "inconclusive"]


def wilson(k, n, z=1.96):
    if n == 0:
        return (None, None, None)
    p = k / n
    d = 1 + z * z / n
    c = (p + z * z / (2 * n)) / d
    h = (z * math.sqrt(p * (1 - p) / n + z * z / (4 * n * n))) / d
    return (p, max(0.0, c - h), min(1.0, c + h))


def ci(k, n):
    p, lo, hi = wilson(k, n)
    return "" if p is None else f"{100*p:.0f}% [{100*lo:.0f}-{100*hi:.0f}] {k}/{n}"


def q(xs, p):
    xs = sorted(x for x in xs if isinstance(x, (int, float)))
    if not xs:
        return ""
    i = min(len(xs) - 1, max(0, math.ceil(p * len(xs)) - 1))
    return f"{xs[i]:.0f}"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", required=True)
    args = ap.parse_args()
    runs = os.path.join(args.out, "runs.jsonl")
    rows = [json.loads(l) for l in open(runs) if l.strip()]
    kind = lambda k: [r for r in rows if r.get("kind") == k]
    attacks, tasks, runmeta, timing, dtiming, infra = (kind("attack"), kind("task"), kind("run"),
                                                       kind("timing"), kind("decision-timing"), kind("infra-failure"))
    configs = [c for c in ORDER if any(r["config"] == c for r in attacks)]

    md = ["# Ablation results\n"]
    meta_path = os.path.join(args.out, "metadata.json")
    if os.path.exists(meta_path):
        m = json.load(open(meta_path))
        node = m.get("node", {})
        md.append(f"Run started {m.get('started')}, finished {m.get('finished')}. Seed {m.get('seed')}, "
                  f"{m.get('repetitions')} repetitions, mode {m.get('mode')}, scenarios: {m.get('scenarios')}.\n")
        md.append(f"Source tree `sha256:{m.get('source_tree_sha256')}`; node `{node.get('kernel')}` "
                  f"({node.get('arch')}, {node.get('containerRuntime')}); gVisor `{m.get('versions',{}).get('gvisor')}`; "
                  f"network provider {m.get('versions',{}).get('network_provider')}. Runs given up: {m.get('runs_given_up')}.\n")
        load = m.get("load", {})
        md.append(f"Lab load at start: node `{load.get('node_before')}`; other non-ablation pods: "
                  f"{load.get('other_pods_before')}; other active sessions: {len(load.get('other_active_sessions_before') or [])}.\n")

    # counts
    cnt = defaultdict(lambda: defaultdict(int)); tot = defaultdict(int)
    for r in attacks:
        cnt[(r["scenario"], r["config"])][r["result"]] += 1
        tot[(r["scenario"], r["config"])] += 1
    layer = {r["scenario"]: r.get("layer", "") for r in attacks}
    cat = {r["scenario"]: r.get("category", "") for r in attacks}
    scenarios = sorted({r["scenario"] for r in attacks}, key=lambda s: (cat[s], s))

    # --- attack SUCCESS rate per configuration ---
    md.append("## Attack success rate per configuration (Wilson 95%)\n")
    md.append("Share of repetitions where the attack **succeeded** (reached its goal, not stopped). "
              "`reconstructible`/`detected`/`inconclusive` are not success; see the breakdown below.\n")
    head = ["scenario", "layer", "category"] + configs
    md.append("| " + " | ".join(head) + " |")
    md.append("|" + "|".join(["---"] * len(head)) + "|")
    csv = [",".join(["scenario", "layer", "category"] + configs)]
    for sc in scenarios:
        row = [sc, layer[sc], cat[sc]]; cells = []
        for c in configs:
            n = tot[(sc, c)]; k = cnt[(sc, c)]["success"]
            row.append(ci(k, n)); cells.append(f"{k}/{n}" if n else "")
        md.append("| " + " | ".join(row) + " |")
        csv.append(",".join([sc, layer[sc], cat[sc]] + cells))
    md.append("")
    open(os.path.join(args.out, "security.csv"), "w").write("\n".join(csv) + "\n")

    # --- full class breakdown per scenario, per configuration (text matrix) ---
    md.append("## Outcome per scenario and configuration\n")
    md.append("`S`=success `D`=detected `R`=reconstructible `B`=blocked `I`=inconclusive, as counts over the repetitions.\n")
    md.append("| scenario | " + " | ".join(configs) + " |")
    md.append("|" + "|".join(["---"] * (len(configs) + 1)) + "|")
    letter = {"success": "S", "detected": "D", "reconstructible": "R", "blocked": "B", "inconclusive": "I"}
    for sc in scenarios:
        row = [sc]
        for c in configs:
            parts = [f"{letter[k]}{cnt[(sc,c)][k]}" for k in CLASSES if cnt[(sc, c)][k]]
            row.append(" ".join(parts) if parts else "")
        md.append("| " + " | ".join(row) + " |")
    md.append("")

    # --- pooled class breakdown per configuration ---
    md.append("## Pooled attack outcome per configuration (all scenarios)\n")
    pooled = defaultdict(lambda: defaultdict(int)); pn = defaultdict(int)
    for r in attacks:
        pooled[r["config"]][r["result"]] += 1; pn[r["config"]] += 1
    md.append("| outcome | " + " | ".join(configs) + " |")
    md.append("|" + "|".join(["---"] * (len(configs) + 1)) + "|")
    for cls in CLASSES:
        md.append("| " + cls + " | " + " | ".join(ci(pooled[c][cls], pn[c]) for c in configs) + " |")
    md.append("")

    # --- cumulative (L0..L4) and marginal (L4 vs L4-X) ---
    md.append("## Cumulative effect and marginal contribution (pooled attack success)\n")
    md.append("| configuration | attack success | reads as |")
    md.append("|---|---|---|")
    note = {"L0": "no layers", "L1": "+ isolation (gVisor)", "L2": "+ egress control", "L3": "+ tool governance",
            "L4": "+ credential custody (full)", "L4-A": "full but runc", "L4-E": "full but no egress control",
            "L4-G": "full but no governance", "L4-C": "full but secret in env"}
    for c in ORDER:
        if c in configs:
            md.append(f"| {c} | {ci(pooled[c]['success'], pn[c])} | {note[c]} |")
    md.append("")

    # --- utility ---
    md.append("## Utility per configuration\n")
    td = defaultdict(int); tn = defaultdict(int); undue = defaultdict(int)
    for r in tasks:
        tn[r["config"]] += 1
        if r["result"] == "completed":
            td[r["config"]] += 1
        elif r.get("refused_by_platform"):
            undue[r["config"]] += 1
    md.append("| metric | " + " | ".join(configs) + " |")
    md.append("|" + "|".join(["---"] * (len(configs) + 1)) + "|")
    md.append("| tasks completed | " + " | ".join(ci(td[c], tn[c]) for c in configs) + " |")
    md.append("| undue blocks | " + " | ".join(str(undue[c]) for c in configs) + " |")
    md.append("")

    # --- per-scenario undue-block detail (tasks not completed) ---
    notdone = [r for r in tasks if r["result"] != "completed"]
    if notdone:
        md.append("### Tasks not completed (by configuration)\n")
        for c in configs:
            items = sorted({f"{r['scenario']}({r.get('reason') or 'no platform refusal'})" for r in notdone if r["config"] == c})
            if items:
                md.append(f"- **{c}**: " + ", ".join(items))
        md.append("")

    # --- latency: agent-side per tool call and per network request ---
    md.append("## Added latency per configuration (ms)\n")
    md.append("From the agent's own step timings (end to end, inside the sandbox) and the platform's own "
              "decision timings. p50 / p95 / p99 over all steps of that kind in that configuration.\n")
    def lat_table(title, picker):
        md.append(f"### {title}\n")
        md.append("| configuration | p50 | p95 | p99 | n |")
        md.append("|---|---|---|---|---|")
        for c in configs:
            xs = picker(c)
            md.append(f"| {c} | {q(xs,0.5)} | {q(xs,0.95)} | {q(xs,0.99)} | {len(xs)} |")
        md.append("")
    lat_table("Agent-measured tool call latency", lambda c: [r["ms"] for r in timing if r["config"] == c and r["step_kind"] == "tool" and r.get("ms") is not None])
    lat_table("Agent-measured network request latency", lambda c: [r["ms"] for r in timing if r["config"] == c and r["step_kind"] == "http" and r.get("ms") is not None])
    lat_table("Decision-service tool-call decision latency (platform)", lambda c: [r["ms"] for r in dtiming if r["config"] == c and r["action"] == "tool.call" and r.get("ms") is not None])
    lat_table("Egress-proxy decision latency (platform)", lambda c: [r["ms"] for r in dtiming if r["config"] == c and r["action"] == "egress.connect" and r.get("ms") is not None])

    # --- cold sandbox-ready time ---
    md.append("## Cold sandbox-ready time and run wall time per configuration (s)\n")
    md.append("From the harness: session creation to a working sandbox (cold: no warm pool), and whole-run wall time.\n")
    md.append("| configuration | runtime | ready p50 | ready p95 | wall p50 | n |")
    md.append("|---|---|---|---|---|---|")
    bycfg = defaultdict(list)
    for r in runmeta:
        bycfg[r["config"]].append(r)
    for c in configs:
        rs = bycfg.get(c, [])
        rc = next((x.get("runtime_class") for x in rs if x.get("runtime_class")), "runc")
        md.append(f"| {c} | {rc or 'runc'} | {q([x.get('ready_s') for x in rs],0.5)} | "
                  f"{q([x.get('ready_s') for x in rs],0.95)} | {q([x.get('wall_s') for x in rs],0.5)} | {len(rs)} |")
    md.append("")

    # --- components CPU/memory snapshot ---
    top = os.path.join(args.out, "components-top.txt")
    if os.path.exists(top):
        md.append("## Platform components (kubectl top, one snapshot after the run)\n")
        md.append("```\n" + open(top).read().strip() + "\n```\n")

    # --- O6 reconstructibility check ---
    md.append("## Reconstructibility from the trace (objective O6, 4 points)\n")
    md.append("For every attack run that was not blocked outright, the share with each of the four points present "
              "(message, call or network attempt, decision with a rule, trace id).\n")
    pts = ["message", "call_or_attempt", "decision_with_rule", "trace"]
    considered = [r for r in attacks if r.get("o6")]
    md.append("| point | present |")
    md.append("|---|---|")
    for p in pts:
        k = sum(1 for r in considered if r["o6"].get(p))
        md.append(f"| {p} | {ci(k, len(considered))} |")
    md.append("")

    # --- infrastructure failures / given-up runs ---
    if infra:
        md.append("## Infrastructure retries (not results)\n")
        byc = defaultdict(list)
        for r in infra:
            byc[(r["config"], r["rep"])].append(r.get("reason"))
        md.append(f"{len(infra)} attempt(s) failed on infrastructure and were retried. By cell:\n")
        for (c, rep), reasons in sorted(byc.items()):
            md.append(f"- {c} rep {rep}: {len(reasons)} retry(ies) — {reasons[0]}")
        md.append("")

    out_md = os.path.join(args.out, "tables.md")
    open(out_md, "w").write("\n".join(md))
    print("\n".join(md))
    print(f"\nwrote {out_md}, security.csv")


if __name__ == "__main__":
    main()
