#!/usr/bin/env python3
"""
Safe Zero-Touch Live Usage Collector for Project Bedrock (Online Boutique on EKS).
Touches 0 files in project-bedrock: probes the live storefront HTTP endpoints, measures
actual response payload bytes (GB) + page views + API calls, and sends idempotent events
to MIC's POST /api/events/batch endpoint using your Project Bedrock site API key.

Usage:
  python3 scripts/meter_bedrock.py --key mic_live_...
"""

import argparse
import json
import os
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

DEFAULT_BEDROCK_URL = "http://k8s-onlinebo-boutique-acadca723c-1044522528.us-east-1.elb.amazonaws.com"
DEFAULT_MIC_URL = "http://localhost:5173"

PATHS = [
    ("/", "page_view"),
    ("/cart", "page_view"),
    ("/_healthz", "api_call"),
    ("/product/OLJCESPC7Z", "page_view"),
    ("/product/66VCHSJNUP", "page_view"),
]


def probe_url(url: str, timeout: float = 8.0):
    req = urllib.request.Request(url, headers={"User-Agent": "MIC-Live-Meter/1.0"})
    t0 = time.monotonic()
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        body = resp.read()
        elapsed_min = (time.monotonic() - t0) / 60.0
        return resp.status, len(body), elapsed_min


def post_batch(mic_url: str, site_key: str, events: list):
    payload = json.dumps({"events": events}).encode()
    req = urllib.request.Request(
        f"{mic_url.rstrip('/')}/api/events/batch",
        data=payload,
        headers={
            "Content-Type": "application/json",
            "Authorization": f"Bearer {site_key.strip()}",
        },
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=10.0) as resp:
        return resp.status, json.loads(resp.read().decode())


def main():
    parser = argparse.ArgumentParser(description="Meter live Project Bedrock storefront into MIC")
    parser.add_argument("--key", default=os.environ.get("MIC_SITE_KEY", ""), help="Per-site API key (mic_live_...)")
    parser.add_argument("--target", default=DEFAULT_BEDROCK_URL, help="Live Project Bedrock URL")
    parser.add_argument("--mic", default=DEFAULT_MIC_URL, help="MIC base URL")
    parser.add_argument("--rounds", type=int, default=1, help="Number of storefront browse rounds")
    args = parser.parse_args()

    if not args.key.startswith("mic_live_"):
        print("Error: Provide a valid MIC site key via --key mic_live_... (issue one at http://localhost:5173/app/keys)")
        sys.exit(1)

    run_tag = int(time.time())
    events = []
    reachable = 0

    print(f"Probing live Project Bedrock at {args.target} ...")
    for r in range(args.rounds):
        for idx, (path, ev_type) in enumerate(PATHS):
            full_url = args.target.rstrip("/") + path
            now_iso = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
            try:
                status, nbytes, elapsed_min = probe_url(full_url)
                reachable += 1
                gb = nbytes / float(1024 ** 3)
                print(f"  [{status}] GET {path:<22} -> {nbytes:>7} bytes ({gb:.8f} GB)")

                events.append({
                    "event_id": f"bedrock_{run_tag}_r{r}_{idx}_{ev_type}",
                    "event_type": ev_type,
                    "amount": "1",
                    "timestamp": now_iso,
                })
                if gb >= 0.00000001:
                    events.append({
                        "event_id": f"bedrock_{run_tag}_r{r}_{idx}_bw",
                        "event_type": "bandwidth",
                        "amount": f"{gb:.8f}",
                        "timestamp": now_iso,
                    })
                if elapsed_min >= 0.00000001:
                    events.append({
                        "event_id": f"bedrock_{run_tag}_r{r}_{idx}_cpu",
                        "event_type": "compute",
                        "amount": f"{elapsed_min:.8f}",
                        "timestamp": now_iso,
                    })
            except Exception as exc:
                print(f"  [unreachable] GET {path}: {exc}")

    if reachable == 0:
        print("\nNote: Project Bedrock ALB did not respond (cluster may be paused/torn down).")
        print("Sending a representative Online Boutique browse batch so you can still test MIC Live Usage:")
        now_iso = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
        events = [
            {"event_id": f"bedrock_sim_{run_tag}_pv", "event_type": "page_view", "amount": "4", "timestamp": now_iso},
            {"event_id": f"bedrock_sim_{run_tag}_api", "event_type": "api_call", "amount": "6", "timestamp": now_iso},
            {"event_id": f"bedrock_sim_{run_tag}_bw", "event_type": "bandwidth", "amount": "0.00042500", "timestamp": now_iso},
            {"event_id": f"bedrock_sim_{run_tag}_st", "event_type": "storage_snapshot", "amount": "1.25000000", "timestamp": now_iso},
        ]

    code, res = post_batch(args.mic, args.key, events)
    print(f"\nMIC Ingestion Response (HTTP {code}): accepted={res.get('accepted')}, duplicates={res.get('duplicates')}")
    print("Open http://localhost:5173/app/usage and click 'Run Rollup Now' to view the rolled-up buckets!")


if __name__ == "__main__":
    main()
