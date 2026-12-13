"""Token/cost analysis for ah44-token-qualification-v1.

Usage: python -I analyze.py <report.json> > analysis.json
Pairs are consecutive (direct, code) rows for the same task, as in summarizeEvaluation.
Prices: gpt-4.1-2025-04-14 list, $2/M input (uncached), $8/M output.
"""

import json
import math
import random
import statistics
import sys

IN_PRICE, OUT_PRICE = 2e-6, 8e-6


def pairs(rows):
    out = []
    for i in range(0, len(rows) - 1, 2):
        a, b = rows[i], rows[i + 1]
        if a["task"] != b["task"] or a["arm"] == b["arm"]:
            continue
        d, c = (a, b) if a["arm"] == "direct" else (b, a)
        out.append((d, c))
    return out


def cls(task):
    return task.split("-")[0] if not task.startswith("bfcl") else "public"


def tokens(r):
    return r["input_tokens_observed"] + r["output_tokens_observed"]


def cost(r):
    return r["input_tokens_observed"] * IN_PRICE + r["output_tokens_observed"] * OUT_PRICE


def reduction(ps, metric):
    d = sum(metric(p[0]) for p in ps)
    c = sum(metric(p[1]) for p in ps)
    return 1 - c / d if d else None


def bootstrap(ps, metric, n=10000, seed=12):
    rng = random.Random(seed)
    vals = []
    for _ in range(n):
        sample = [ps[rng.randrange(len(ps))] for _ in ps]
        r = reduction(sample, metric)
        if r is not None:
            vals.append(r)
    vals.sort()
    return [round(vals[int(0.025 * len(vals))], 4), round(vals[int(0.975 * len(vals)) - 1], 4)]


def loss_upper(failures, n):
    lo, hi = 0.0, 1.0
    for _ in range(60):
        p = (lo + hi) / 2
        cdf = sum(math.comb(n, k) * p**k * (1 - p) ** (n - k) for k in range(failures + 1))
        lo, hi = (p, hi) if cdf > 0.05 else (lo, p)
    return hi


def summarize(ps):
    matched = [p for p in ps if p[0]["success"] and p[1]["success"]]
    res = {
        "pairs": len(ps),
        "direct_success": sum(p[0]["success"] for p in ps),
        "code_success": sum(p[1]["success"] for p in ps),
        "code_only_losses": sum(p[0]["success"] and not p[1]["success"] for p in ps),
        "direct_only_losses": sum(p[1]["success"] and not p[0]["success"] for p in ps),
        "matched_pairs": len(matched),
    }
    res["one_sided_95_code_loss_upper"] = round(loss_upper(res["code_only_losses"], len(ps)), 4) if ps else None
    if matched:
        for arm, i in (("direct", 0), ("code", 1)):
            rows = [p[i] for p in matched]
            res[arm] = {
                "mean_input_tokens": round(statistics.mean(r["input_tokens_observed"] for r in rows), 1),
                "mean_output_tokens": round(statistics.mean(r["output_tokens_observed"] for r in rows), 1),
                "mean_model_calls": round(statistics.mean(r["invocation_attempts"] for r in rows), 2),
                "median_latency_ms": statistics.median(r["latency_ms"] for r in rows),
                "usd_per_1000_tasks": round(1000 * statistics.mean(cost(r) for r in rows), 3),
            }
        res["input_token_reduction"] = round(reduction(matched, lambda r: r["input_tokens_observed"]), 4)
        res["output_token_reduction"] = round(reduction(matched, lambda r: r["output_tokens_observed"]), 4)
        res["total_token_reduction"] = round(reduction(matched, tokens), 4)
        res["total_token_reduction_95ci"] = bootstrap(matched, tokens)
        res["model_cost_reduction"] = round(reduction(matched, cost), 4)
        res["model_cost_reduction_95ci"] = bootstrap(matched, cost)
        res["call_reduction"] = round(reduction(matched, lambda r: r["invocation_attempts"]), 4)
        res["latency_increase"] = round(-reduction(matched, lambda r: r["latency_ms"]), 4)
    # All attempts, failures included: what the workload actually costs per success.
    for arm, i in (("direct", 0), ("code", 1)):
        succ = sum(p[i]["success"] for p in ps)
        spent = sum(cost(p[i]) for p in ps)
        res[f"{arm}_all_attempt_usd_per_1000_successes"] = round(1000 * spent / succ, 3) if succ else None
    return res


def main():
    report = json.load(open(sys.argv[1], encoding="utf-8"))
    rows = report["observations"]
    ps = pairs(rows)
    original = [p for p in ps if cls(p[0]["task"]) != "public"]
    out = {
        "report_commit": report["commit"],
        "provider_calls": report["provider_calls"],
        "model_cost_upper_usd": report["confirmed_model_cost_upper_micro_usd"] / 1e6,
        "vm_create_attempts": report["vm_create_attempts"],
        "sandbox_compute_reserved_usd": report["sandbox_compute_reserved_micro_usd"] / 1e6,
        "halted": report["halted"],
        "original_all": summarize(original),
        "by_class": {k: summarize([p for p in ps if cls(p[0]["task"]) == k]) for k in ("filter", "chain", "fanout", "public")},
        "by_round": {str(r): summarize([p for p in original if p[0].get("round") == r]) for r in (1, 2, 3, 4)},
    }
    json.dump(out, sys.stdout, indent=2)
    print()


if __name__ == "__main__":
    main()
