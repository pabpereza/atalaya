#!/usr/bin/env python3
# Copyright 2026 Pablo Pérez. SPDX-License-Identifier: Apache-2.0
# Part of Atalaya, developed as the Trabajo Fin de Estudios of the Grado en Ingeniería
# Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez.
"""Tables of the scalability experiment (O8).

  aggregate.py RESULT_DIR      print the figures of one pass
  aggregate.py                 read every pass under results/ and write results/README.md

Only the standard library is used. The figures come from summary.json, written by the load
generator; what each one means is in README.md.
"""
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
RESULTS = os.path.join(HERE, "results")


def load(directory):
    with open(os.path.join(directory, "summary.json")) as f:
        run = json.load(f)
    run["_name"] = os.path.basename(os.path.normpath(directory))
    return run


def ms(seconds):
    return "-" if seconds is None else f"{seconds * 1000:.0f}"


def mib(value):
    return "-" if not value else f"{value / (1024 * 1024):.0f}"


def num(value, digits=0):
    return "-" if value is None else f"{value:.{digits}f}"


def table(header, rows):
    out = ["| " + " | ".join(header) + " |", "|" + "|".join("---" for _ in header) + "|"]
    out += ["| " + " | ".join(str(c) for c in row) + " |" for row in rows]
    return "\n".join(out)


def label(run):
    p = run["parameters"]
    return f'{p["sessions"]} sessions / {p["agents"]} agents' + (f', warm {p["warm_per_agent"]}' if p["warm_per_agent"] else ", cold")


def latency_rows(runs, phase):
    rows = []
    for run in runs:
        lat = run[phase]["latency"]
        rows.append([run["_name"], label(run), f'{lat["ready"]}/{lat["requested"]}', ms(lat["p50_s"]), ms(lat["p95_s"]),
                     ms(lat["p99_s"]), ms(lat["max_s"]), num(lat["wall_s"], 1), num(lat["throughput_per_s"], 1)])
    return rows


def controller_rows(runs):
    rows = []
    for run in runs:
        for phase in ("agents", "sessions"):
            for name, c in sorted(run[phase]["operator_controllers"].items()):
                d, q = c["reconcile_duration"], c["queue_wait"]
                depth = run["peaks"].get(f"operator/workqueue_depth/{name}")
                rows.append([run["_name"], phase, name, num(c["reconciles"]), num(c["errors"]), ms(d["p50_s"]), ms(d["p95_s"]),
                             ms(d["p99_s"]), ms(q["p50_s"]), ms(q["p99_s"]), num(depth)])
    return rows


def process_rows(runs):
    rows = []
    for run in runs:
        for phase in ("agents", "sessions"):
            for name, p in sorted(run[phase]["processes"].items()):
                rows.append([run["_name"], phase, name, num(p["cpu_seconds"], 2), num(p["cpu_cores_avg"], 3), mib(p["rss_bytes_start"]),
                             mib(p["rss_bytes_end"]), mib(run["peaks"].get(f"{name}/rss_bytes")), mib(p["go_heap_inuse_bytes_end"])])
    return rows


def pod_rows(runs):
    rows = []
    for run in runs:
        pods = {}
        for key, value in run["peaks"].items():
            if key.startswith("pod/"):
                _, namespace, workload, metric = key.split("/")
                pods.setdefault((namespace, workload), {})[metric] = value
        for (namespace, workload), v in sorted(pods.items()):
            rows.append([run["_name"], namespace, workload, num(v.get("cpu_cores"), 3), mib(v.get("memory_bytes"))])
    return rows


def api_rows(runs):
    rows = []
    for run in runs:
        for phase in ("agents", "sessions"):
            api = run[phase]["api_server"]
            if not api.get("requests_by_verb"):
                continue
            for verb, n in sorted(api["requests_by_verb"].items()):
                lat = api["latency_by_verb"].get(verb)
                rows.append([run["_name"], phase, verb, num(n), num(n / run[phase]["seconds"], 1) if run[phase]["seconds"] else "-",
                             ms(lat["p50_s"]) if lat else "-", ms(lat["p95_s"]) if lat else "-", ms(lat["p99_s"]) if lat else "-"])
            rows.append([run["_name"], phase, "**all**", num(api["requests_total"]), num(api["requests_per_s"], 1), "", "", f'errors: {num(api["errors_5xx_429"])}'])
    return rows


def report(runs, pods=True):
    parts = [
        "### Sessions: creation to `Working`, as a client sees it (ms)\n",
        table(["Pass", "Load", "Working", "p50", "p95", "p99", "max", "wall (s)", "sessions/s"], latency_rows(runs, "sessions")),
        "\n### Agents: creation to `Ready` (ms)\n",
        table(["Pass", "Load", "Ready", "p50", "p95", "p99", "max", "wall (s)", "agents/s"], latency_rows(runs, "agents")),
        "\n### Operator: reconciles per controller (controller-runtime; ms, from histogram buckets)\n",
        table(["Pass", "Phase", "Controller", "Reconciles", "Errors", "p50", "p95", "p99", "queue wait p50", "queue wait p99", "max queue depth"], controller_rows(runs)),
        "\n### Processes of the platform (their own `process_*` metrics)\n",
        table(["Pass", "Phase", "Process", "CPU (s)", "CPU (cores, avg)", "RSS start (MiB)", "RSS end (MiB)", "RSS peak (MiB)", "Go heap end (MiB)"], process_rows(runs)),
        "\n### API server: requests during each phase, every client included (latency in ms, from histogram buckets)\n",
        table(["Pass", "Phase", "Verb", "Requests", "per second", "p50", "p95", "p99"], api_rows(runs)),
    ]
    if pods:
        parts += ["\n### Other pods: peak CPU and memory as the kubelet reports them (metrics API)\n",
                  table(["Pass", "Namespace", "Workload", "CPU peak (cores)", "Memory peak (MiB)"], pod_rows(runs))]
    return "\n".join(parts) + "\n"


def environment(runs):
    lines = []
    for run in runs:
        env = run.get("environment", {})
        node = env.get("node", {})
        label = f'**{env["label"]}**. ' if env.get("label") else ""
        lines.append(f'- `{run["_name"]}` ({run["started_at"]}): {label}Kubernetes {env.get("kubernetes")}, node {node.get("cpu")} CPU / {node.get("memory")}, '
                     f'kernel {node.get("kernel")}, KWOK {env.get("kwok")} with {env.get("simulated_nodes")} simulated nodes, '
                     f'operator `{env.get("operator_image")}` ({env.get("source")}), args `{" ".join(env.get("operator_args", []))}`, '
                     f'rate {run["parameters"]["rate_per_s"]:.0f}/s, {run.get("sessions_routed_at_end")} sessions routed at the end'
                     + (f', host load at the start {"/".join(str(x) for x in env["host"]["load_average_1m_5m_15m"])} on {env["host"]["cpus"]} CPUs'
                        if env.get("host") else ', host load not recorded'))
    return "\n".join(lines) + "\n"


def main():
    if len(sys.argv) > 1:
        runs = [load(d) for d in sys.argv[1:]]
        print(report(runs, pods=False))
        return
    names = sorted(d for d in os.listdir(RESULTS) if os.path.exists(os.path.join(RESULTS, d, "summary.json"))) if os.path.isdir(RESULTS) else []
    if not names:
        sys.exit("no results under " + RESULTS)
    runs = [load(os.path.join(RESULTS, d)) for d in names]
    text = ("# Scalability results (O8)\n\nGenerated by `aggregate.py` from the passes in this directory; do not edit. "
            "What is and is not measured is explained in `../README.md`.\n\n## Environment of each pass\n\n"
            + environment(runs) + "\n## Figures\n\n" + report(runs))
    with open(os.path.join(RESULTS, "README.md"), "w") as f:
        f.write(text)
    print(text)


if __name__ == "__main__":
    main()
