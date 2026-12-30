#!/usr/bin/env python3
"""Load / stress test script for magic-bot (standard library only).

Drives a configurable number of concurrent keep-alive workers against one HTTP
endpoint and reports throughput and latency percentiles. Useful for validating
rate limits, body limits and general stability before a release.

Examples:
  python scripts/loadtest.py --url http://127.0.0.1:8080/healthz -c 32 -n 2000
  python scripts/loadtest.py --url http://127.0.0.1:8080/v1/models -c 16 -d 15 --bearer sk-...
  python scripts/loadtest.py --url http://127.0.0.1:8080/api/auth/login \
      --method POST --body '{"email":"a@b.c","password":"wrong"}' -c 8 -n 200

Notes:
  * In duration mode (--duration) each worker loops until the deadline; in
    request mode (--requests) the total number of requests is split across
    workers.
  * Non-2xx responses and transport errors are both counted as failures and
    listed in the summary. Exit status is 1 when any failure occurred, unless
    --allow-failures is passed (e.g. when deliberately probing rate limits).
"""

import argparse
import http.client
import json
import ssl
import statistics
import sys
import threading
import time
import urllib.parse


class Stats:
    def __init__(self):
        self.lock = threading.Lock()
        self.latencies = []  # milliseconds
        self.statuses = {}
        self.errors = {}

    def record(self, status, latency_ms, error=None):
        with self.lock:
            if error is not None:
                key = error[:120]
                self.errors[key] = self.errors.get(key, 0) + 1
            else:
                self.statuses[status] = self.statuses.get(status, 0) + 1
            self.latencies.append(latency_ms)


def percentile(sorted_values, pct):
    if not sorted_values:
        return 0.0
    if pct <= 0:
        return sorted_values[0]
    if pct >= 100:
        return sorted_values[-1]
    rank = int((pct / 100.0) * len(sorted_values) + 0.999999) - 1
    rank = max(0, min(rank, len(sorted_values) - 1))
    return sorted_values[rank]


def make_connection(base, timeout):
    parsed = urllib.parse.urlsplit(base)
    if parsed.scheme not in ("http", "https"):
        raise SystemExit("url must start with http:// or https://")
    host = parsed.hostname or "127.0.0.1"
    port = parsed.port or (443 if parsed.scheme == "https" else 80)
    if parsed.scheme == "https":
        ctx = ssl.create_default_context()
        return http.client.HTTPSConnection(host, port, timeout=timeout, context=ctx)
    return http.client.HTTPConnection(host, port, timeout=timeout)


def main():
    ap = argparse.ArgumentParser(description="Load test a magic-bot HTTP endpoint")
    ap.add_argument("--url", required=True, help="full endpoint URL, e.g. http://127.0.0.1:8080/healthz")
    ap.add_argument("--method", default="GET", help="HTTP method (default GET)")
    ap.add_argument("-c", "--concurrency", type=int, default=16, help="concurrent workers")
    ap.add_argument("-n", "--requests", type=int, default=0, help="total requests (mutually exclusive with --duration)")
    ap.add_argument("-d", "--duration", type=float, default=0, help="run duration in seconds")
    ap.add_argument("--timeout", type=float, default=10.0, help="per-request timeout in seconds")
    ap.add_argument("--warmup", type=int, default=10, help="warmup requests excluded from stats")
    ap.add_argument("--body", default="", help="request body (string)")
    ap.add_argument("--content-type", default="", help="Content-Type header (default JSON when --body is set)")
    ap.add_argument("--bearer", default="", help="Authorization: Bearer token")
    ap.add_argument("--api-key", default="", help="x-api-key header value")
    ap.add_argument("--header", action="append", default=[], help="extra header 'Name: Value' (repeatable)")
    ap.add_argument("--insecure", action="store_true", help="skip TLS verification")
    ap.add_argument("--allow-failures", action="store_true", help="exit 0 even if some requests failed")
    ap.add_argument("--json", action="store_true", help="print the summary as JSON")
    args = ap.parse_args()

    if args.concurrency < 1:
        raise SystemExit("--concurrency must be >= 1")
    if args.requests <= 0 and args.duration <= 0:
        args.requests = 200
    if args.requests > 0 and args.duration > 0:
        raise SystemExit("use either --requests or --duration, not both")

    parsed = urllib.parse.urlsplit(args.url)
    target = parsed.path or "/"
    if parsed.query:
        target += "?" + parsed.query
    base = f"{parsed.scheme}://{parsed.netloc}"

    headers = {"Connection": "keep-alive", "User-Agent": "magic-bot-loadtest/1.0"}
    if args.body:
        headers["Content-Type"] = args.content_type or "application/json"
    if args.bearer:
        headers["Authorization"] = "Bearer " + args.bearer
    if args.api_key:
        headers["x-api-key"] = args.api_key
    for raw in args.header:
        if ":" not in raw:
            raise SystemExit(f"invalid --header {raw!r}, expected 'Name: Value'")
        name, value = raw.split(":", 1)
        headers[name.strip()] = value.strip()

    method = args.method.upper()
    body = args.body.encode("utf-8") if args.body else None

    ctx = ssl._create_unverified_context() if args.insecure else None

    def connect():
        h = make_connection(base, args.timeout)
        if ctx is not None and isinstance(h, http.client.HTTPSConnection):
            h._context = ctx  # noqa: SLF001 - documented attribute on HTTPSConnection
        return h

    # Warmup: open connections and prime the server path.
    if args.warmup > 0:
        warm = connect()
        for _ in range(args.warmup):
            try:
                warm.request(method, target, body=body, headers=headers)
                warm.getresponse().read()
            except Exception:
                warm.close()
                warm = connect()
        warm.close()

    stats = Stats()
    counter_lock = threading.Lock()
    issued = [0]
    start_barrier = threading.Barrier(args.concurrency + 1)

    def next_request():
        with counter_lock:
            issued[0] += 1
            return issued[0]

    def worker():
        conn = None
        deadline = None
        start_barrier.wait()
        if args.duration > 0:
            deadline = time.monotonic() + args.duration
        while True:
            if deadline is not None:
                if time.monotonic() >= deadline:
                    break
            else:
                if next_request() > args.requests:
                    break
            if conn is None:
                conn = connect()
            t0 = time.perf_counter()
            try:
                conn.request(method, target, body=body, headers=headers)
                resp = conn.getresponse()
                data = resp.read()
                elapsed = (time.perf_counter() - t0) * 1000.0
                stats.record(resp.status, elapsed)
                if resp.status >= 400:
                    # Server may close the connection on errors; keep it simple.
                    conn.close()
                    conn = None
                _ = data
            except Exception as exc:  # transport-level failure
                elapsed = (time.perf_counter() - t0) * 1000.0
                stats.record(0, elapsed, error=f"{type(exc).__name__}: {exc}")
                try:
                    if conn is not None:
                        conn.close()
                except Exception:
                    pass
                conn = None
        if conn is not None:
            conn.close()

    threads = [threading.Thread(target=worker, daemon=True) for _ in range(args.concurrency)]
    for t in threads:
        t.start()
    start_barrier.wait()
    t_start = time.perf_counter()
    for t in threads:
        t.join()
    wall = time.perf_counter() - t_start

    lat = sorted(stats.latencies)
    total = len(lat)
    ok = sum(v for code, v in stats.statuses.items() if 200 <= code < 400)
    failures = total - ok
    failed_requests = sum(stats.errors.values()) + sum(
        v for code, v in stats.statuses.items() if code >= 400
    )

    summary = {
        "url": args.url,
        "method": method,
        "concurrency": args.concurrency,
        "duration_s": round(wall, 3),
        "requests": total,
        "ok": ok,
        "failures": failed_requests,
        "rps": round(total / wall, 1) if wall > 0 else 0.0,
        "latency_ms": {
            "min": round(lat[0], 2) if lat else 0.0,
            "mean": round(statistics.fmean(lat), 2) if lat else 0.0,
            "p50": round(percentile(lat, 50), 2),
            "p90": round(percentile(lat, 90), 2),
            "p95": round(percentile(lat, 95), 2),
            "p99": round(percentile(lat, 99), 2),
            "max": round(lat[-1], 2) if lat else 0.0,
        },
        "statuses": {str(k): v for k, v in sorted(stats.statuses.items())},
        "errors": dict(sorted(stats.errors.items(), key=lambda kv: -kv[1])[:10]),
    }

    if args.json:
        print(json.dumps(summary, ensure_ascii=False, indent=2))
    else:
        lm = summary["latency_ms"]
        print(f"URL          : {args.url} ({method})")
        print(f"Concurrency  : {args.concurrency}")
        print(f"Duration     : {summary['duration_s']} s")
        print(f"Requests     : {total}  ok={ok}  failed={failures}")
        print(f"Throughput   : {summary['rps']} req/s")
        print(
            "Latency (ms) : "
            f"min={lm['min']} mean={lm['mean']} p50={lm['p50']} p90={lm['p90']} "
            f"p95={lm['p95']} p99={lm['p99']} max={lm['max']}"
        )
        if summary["statuses"]:
            print("Status codes : " + ", ".join(f"{k}={v}" for k, v in summary["statuses"].items()))
        if summary["errors"]:
            print("Errors       :")
            for msg, count in summary["errors"].items():
                print(f"  {count}x {msg}")

    if failures and not args.allow_failures:
        sys.exit(1)


if __name__ == "__main__":
    main()
