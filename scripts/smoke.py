#!/usr/bin/env python3
"""End-to-end smoke test for magic-bot.

Starts the real binary against a fake OpenAI-compatible LLM server, a fake
DingTalk sessionWebhook receiver and the built-in HTTP API, then exercises the
main commercial flows: static-key and account auth (cookie sessions, RBAC,
CSRF), tool-calling SSE stream, multimodal input, content moderation, API keys,
quotas and usage reporting, knowledge base ingest/search, the OpenAI-compatible
/v1 gateway (streaming + non-streaming), webhook signature + delivery and the
-check flag.

Usage: python scripts/smoke.py --bin ./bin/magic-bot   (or bin/magic-bot.exe)
Requires only the Python standard library.
"""

import argparse
import base64
import hashlib
import hmac
import json
import os
import re
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

API_KEY = "smoke-key"
DING_SECRET = "smoke-secret"


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


class FakeLLM(BaseHTTPRequestHandler):
    calls = []
    lock = threading.Lock()

    def log_message(self, *args):
        pass

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        req = json.loads(self.rfile.read(length) or b"{}")
        with FakeLLM.lock:
            FakeLLM.calls.append(req)
        msgs = req.get("messages", [])
        last = msgs[-1] if msgs else {}
        stream = bool(req.get("stream"))
        tool_msgs = [m for m in msgs if m.get("role") == "tool"]

        if last.get("role") == "tool":
            content = "TOOL_RESULT=" + str(last.get("content", ""))[:24]
            self.reply(stream, content=content)
            return
        if "time" in str(last.get("content", "")).lower() and not tool_msgs:
            self.reply(stream, content="", tool_calls=[{
                "id": "call_1", "type": "function",
                "function": {"name": "current_time", "arguments": "{}"},
            }])
            return
        self.reply(stream, content="echo(%d): %s" % (len(msgs), last.get("content", "")))

    def reply(self, stream, content="", tool_calls=None):
        if not stream:
            msg = {"role": "assistant", "content": content}
            if tool_calls:
                msg["tool_calls"] = tool_calls
            body = json.dumps({
                "choices": [{"message": msg, "finish_reason": "tool_calls" if tool_calls else "stop"}],
                "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
            }).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return

        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        if tool_calls:
            for i, tc in enumerate(tool_calls):
                chunk = {"choices": [{"delta": {"tool_calls": [dict(tc, index=i)]}}]}
                self.wfile.write(b"data: " + json.dumps(chunk).encode() + b"\n\n")
                self.wfile.flush()
            chunk = {"choices": [{"delta": {}, "finish_reason": "tool_calls"}]}
            self.wfile.write(b"data: " + json.dumps(chunk).encode() + b"\n\n")
        elif content:
            mid = max(1, len(content) // 2)
            for part in (content[:mid], content[mid:]):
                if not part:
                    continue
                chunk = {"choices": [{"delta": {"content": part}}]}
                self.wfile.write(b"data: " + json.dumps(chunk, ensure_ascii=False).encode() + b"\n\n")
                self.wfile.flush()
            chunk = {"choices": [{"delta": {}, "finish_reason": "stop"}]}
            self.wfile.write(b"data: " + json.dumps(chunk).encode() + b"\n\n")
        usage = {"choices": [], "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}}
        self.wfile.write(b"data: " + json.dumps(usage).encode() + b"\n\n")
        self.wfile.write(b"data: [DONE]\n\n")
        self.wfile.flush()


class HookReceiver(BaseHTTPRequestHandler):
    messages = []
    lock = threading.Lock()

    def log_message(self, *args):
        pass

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(length) or b"{}")
        with HookReceiver.lock:
            HookReceiver.messages.append(body)
        payload = b'{"errcode":0,"errmsg":"ok"}'
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


def check(cond, msg):
    if not cond:
        raise AssertionError(msg)
    print("PASS  " + msg)


class Client:
    def __init__(self, base, api_key=API_KEY):
        self.base = base
        self.api_key = api_key
        self.session_cookie = None

    def request(self, method, path, payload=None, auth=True, raw=False, timeout=20, headers=None):
        url = self.base + path
        data = None
        hdrs = {}
        if payload is not None:
            data = json.dumps(payload).encode("utf-8")
            hdrs["Content-Type"] = "application/json"
        if auth is True and self.api_key:
            hdrs["Authorization"] = "Bearer " + self.api_key
        elif auth == "cookie" and self.session_cookie:
            hdrs["Cookie"] = "mb_session=" + self.session_cookie
        if headers:
            hdrs.update(headers)
        req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
        try:
            resp = urllib.request.urlopen(req, timeout=timeout)
        except urllib.error.HTTPError as e:
            return e.code, e.headers, e.read()
        body = resp.read()
        return resp.status, resp.headers, body

    def json(self, method, path, payload=None, auth=True, timeout=20, headers=None):
        status, hdrs, body = self.request(method, path, payload, auth=auth, timeout=timeout, headers=headers)
        try:
            return status, hdrs, json.loads(body or b"{}")
        except Exception:
            return status, hdrs, {"_raw": body.decode("utf-8", "replace")}

    def stream(self, payload, timeout=30):
        url = self.base + "/api/chat/stream"
        req = urllib.request.Request(
            url, data=json.dumps(payload).encode("utf-8"),
            headers={"Content-Type": "application/json", "Authorization": "Bearer " + self.api_key},
            method="POST",
        )
        deltas, done, error = [], None, None
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            for raw_line in resp:
                line = raw_line.decode("utf-8").strip()
                if not line.startswith("data:"):
                    continue
                ev = json.loads(line[5:].strip())
                if "delta" in ev:
                    deltas.append(ev["delta"])
                elif ev.get("done"):
                    done = ev
                elif "error" in ev:
                    error = ev["error"]
        return deltas, done, error


def cookie_from(headers):
    for sc in headers.get_all("Set-Cookie") or []:
        if sc.startswith("mb_session="):
            return sc.split(";", 1)[0].split("=", 1)[1]
    return None


def ding_headers():
    ts = str(int(time.time() * 1000))
    mac = hmac.new(DING_SECRET.encode(), (ts + "\n" + DING_SECRET).encode(), hashlib.sha256).digest()
    return {"timestamp": ts, "sign": base64.b64encode(mac).decode()}


def wait_for_http(client, timeout=15.0):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        try:
            status, _, _ = client.request("GET", "/healthz", auth=False, timeout=2)
            if status == 200:
                return
            last = "status %d" % status
        except Exception as e:  # noqa: BLE001
            last = str(e)
        time.sleep(0.2)
    raise RuntimeError("server did not become healthy: %s" % last)


def main():
    ap = argparse.ArgumentParser()
    default_bin = os.path.join("bin", "magic-bot.exe" if os.name == "nt" else "magic-bot")
    ap.add_argument("--bin", default=default_bin)
    args = ap.parse_args()
    binary = os.path.abspath(args.bin)
    if not os.path.exists(binary):
        print("binary not found: %s (build it first with: go build -o %s ./cmd/magic-bot)" % (binary, args.bin))
        return 2

    workdir = tempfile.mkdtemp(prefix="magicbot-smoke-")
    llm_port, hook_port, api_port, webhook_port = free_port(), free_port(), free_port(), free_port()
    llm_srv = ThreadingHTTPServer(("127.0.0.1", llm_port), FakeLLM)
    hook_srv = ThreadingHTTPServer(("127.0.0.1", hook_port), HookReceiver)
    for srv in (llm_srv, hook_srv):
        threading.Thread(target=srv.serve_forever, daemon=True).start()

    cfg = {
        "data_dir": os.path.join(workdir, "data"),
        "default_bot": "assistant",
        "providers": {
            "fake": {
                "base_url": "http://127.0.0.1:%d/v1" % llm_port,
                "api_key": "x", "model": "smoke-model",
                "timeout_seconds": 15, "max_retries": 0, "max_concurrent": 4,
            }
        },
        "bots": {
            "assistant": {
                "provider": "fake",
                "system_prompt": "smoke test bot",
                "max_history": 40, "max_tool_rounds": 4,
            }
        },
        "gateway": {
            "max_concurrent_turns": 8,
            "user_rate_limit_per_minute": 600,
            "turn_timeout_seconds": 30,
            "webhook_listen": "127.0.0.1:%d" % webhook_port,
            "http": {
                "enabled": True, "listen": "127.0.0.1:%d" % api_port,
                "api_key": API_KEY, "enable_ui": True, "bot": "assistant",
                "rate_limit_per_minute": 600, "rate_limit_burst": 200,
                "allow_registration": False, "session_ttl_hours": 168,
            },
            "dingtalk": {"enabled": True, "secret": DING_SECRET, "bot": "assistant"},
        },
        "pricing": {"smoke-model": {"prompt_per_million": 1, "completion_per_million": 2}},
        "safety": {"banned_words": ["forbidden-smoke"]},
    }
    cfg_path = os.path.join(workdir, "config.json")
    with open(cfg_path, "w", encoding="utf-8") as f:
        json.dump(cfg, f, ensure_ascii=False, indent=2)

    log_path = os.path.join(workdir, "server.log")
    log_file = open(log_path, "wb")
    proc = subprocess.Popen([binary, "-config", cfg_path, "-log-level", "info"], stdout=log_file, stderr=subprocess.STDOUT)
    client = Client("http://127.0.0.1:%d" % api_port)
    ok = False
    try:
        wait_for_http(client)

        # --- auth -------------------------------------------------------
        status, _, _ = client.request("GET", "/api/bots", auth=False)
        check(status == 401, "unauthenticated API request is rejected with 401")
        status, _, _ = client.request("GET", "/metrics", auth=False)
        check(status == 401, "unauthenticated /metrics is rejected with 401")

        # --- bots -------------------------------------------------------
        status, _, data = client.json("GET", "/api/bots")
        bots = data.get("bots") or []
        check(status == 200 and data.get("default_bot") == "assistant" and len(bots) == 1, "/api/bots lists the assistant bot")
        tools = bots[0].get("tools") or []
        for want in ("current_time", "calculator", "web_fetch", "remember", "remind"):
            check(want in tools, "built-in tool registered: " + want)

        # --- streaming + tool loop -------------------------------------
        deltas, done, error = client.stream({"session_id": "s1", "text": "what time is it"})
        check(error is None, "SSE stream has no error frame")
        check(done is not None and "TOOL_RESULT=" in (done.get("reply") or ""), "SSE stream completes with the tool-loop answer")
        check("".join(deltas).strip() != "", "SSE stream emits delta frames")
        with FakeLLM.lock:
            calls = list(FakeLLM.calls)
        check(len(calls) >= 2, "tool loop made multiple LLM calls (%d)" % len(calls))
        tool_msgs = [m for m in calls[-1]["messages"] if m.get("role") == "tool"]
        check(len(tool_msgs) == 1 and tool_msgs[0].get("tool_call_id") == "call_1", "second LLM call carries the tool result message")

        # --- non-streaming history -------------------------------------
        status, _, data = client.json("POST", "/api/chat", {"session_id": "s1", "text": "again"})
        check(status == 200 and data.get("reply", "").startswith("echo(4):"), "history is carried into the next turn (system+2 history+user)")
        status, _, data = client.json("POST", "/api/chat", {"text": "   "})
        check(status == 400, "empty text is rejected with 400")
        status, _, _ = client.json("GET", "/api/chat")
        check(status == 405, "wrong method returns 405")

        # --- sessions API ----------------------------------------------
        status, _, data = client.json("GET", "/api/sessions?limit=1&offset=0&bot=assistant")
        sessions = data.get("sessions") or []
        check(status == 200 and data.get("total", 0) >= 1 and sessions and sessions[0]["id"] == "http:s1", "GET /api/sessions paginates and lists http:s1")
        status, _, data = client.json("GET", "/api/sessions/http:s1?bot=assistant")
        msgs = data.get("messages") or []
        roles = [m.get("role") for m in msgs]
        check(status == 200 and len(msgs) == 4 and roles == ["user", "assistant", "user", "assistant"] and data.get("message_count") == 4, "GET /api/sessions/{id} returns stored messages")
        status, _, _ = client.json("GET", "/api/sessions/missing?bot=assistant")
        check(status == 404, "unknown session returns 404")
        status, _, _ = client.json("DELETE", "/api/sessions/http:s1?bot=assistant")
        check(status == 200, "DELETE /api/sessions/{id} clears the session")
        status, _, data = client.json("POST", "/api/chat", {"session_id": "s1", "text": "after reset"})
        check(status == 200 and data.get("reply", "").startswith("echo(2):"), "session history is empty after delete")

        # --- usage / stats / metrics -----------------------------------
        status, _, data = client.json("GET", "/api/usage?bot=assistant")
        usage = data.get("usage") or []
        check(status == 200 and usage and usage[0]["requests"] >= 3 and usage[0]["total_tokens"] > 0 and usage[0]["day_tokens"] > 0, "usage counters are recorded")
        status, _, data = client.json("GET", "/api/stats")
        check(status == 200 and data.get("bots") == 1 and data.get("version", "").startswith("0.5."), "/api/stats reports version, bots and metrics")
        check(any(m["name"] == "magicbot_llm_requests_total" for m in data.get("metrics") or []), "/api/stats includes LLM metrics")
        status, headers, body = client.request("GET", "/metrics")
        metrics_text = body.decode("utf-8")
        check(status == 200 and "text/plain" in headers.get("Content-Type", ""), "/metrics serves Prometheus text")
        for needle in ('magicbot_http_requests_total{', 'magicbot_llm_tokens_total{', 'magicbot_tool_calls_total{', 'magicbot_build_info{version="0.5.1"} 1'):
            check(needle in metrics_text, "/metrics contains " + needle)

        # --- Web console (React SPA embedded from web/dist) -------------
        status, headers, body = client.request("GET", "/", auth=False)
        ui = body.decode("utf-8", "replace")
        csp = headers.get("Content-Security-Policy", "")
        check(status == 200 and "default-src 'self'" in csp and "media-src 'self' blob:" in csp,
              "web UI is served with CSP header")
        for needle in ("Magic Bot", "控制台", 'id="root"', "manifest.webmanifest"):
            check(needle in ui, "web console contains " + needle)
        m = re.search(r'src="(/assets/[^"]+\.js)"', ui)
        check(bool(m), "web console references built JS bundle")
        js_status, js_headers, js_body = client.request("GET", m.group(1), auth=False)
        js = js_body.decode("utf-8", "replace")
        check(js_status == 200 and "javascript" in js_headers.get("Content-Type", "") and len(js) > 1000,
              "web console JS bundle is served")
        for needle in ("/api/chat/stream", "/api/approvals", "/api/routines", "/api/media/",
                       "/api/oauth/providers", "/api/billing/plans", "/api/templates"):
            check(needle in js, "web console bundle contains route " + needle)
        m2 = re.search(r'href="(/assets/[^"]+\.css)"', ui)
        check(bool(m2), "web console references built CSS bundle")
        css_status, _, _ = client.request("GET", m2.group(1), auth=False)
        check(css_status == 200, "web console CSS bundle is served")
        icon_status, icon_headers, _ = client.request("GET", "/icon.svg", auth=False)
        check(icon_status == 200 and "image/svg+xml" in icon_headers.get("Content-Type", ""),
              "PWA icon is served")

        # --- accounts: bootstrap admin, login, CSRF, RBAC ---------------
        status, headers, data = client.json("POST", "/api/auth/register",
            {"email": "Admin@Example.com", "password": "password123", "name": "Smoke"}, auth=False)
        admin_cookie = cookie_from(headers)
        check(status == 201 and data.get("user", {}).get("role") == "admin" and admin_cookie, "first registered account becomes admin")
        client.session_cookie = admin_cookie
        status, _, data = client.json("GET", "/api/auth/me", auth="cookie")
        check(status == 200 and data.get("authenticated") and data.get("source") == "cookie" and data.get("has_users")
              and data.get("user", {}).get("email") == "admin@example.com", "/api/auth/me reports the cookie principal")
        status, _, _ = client.json("POST", "/api/auth/register", {"email": "closed@example.com", "password": "password123"}, auth=False)
        check(status == 403, "registration is closed after the first administrator")
        status, _, _ = client.json("POST", "/api/auth/login", {"email": "admin@example.com", "password": "wrongpass1"}, auth=False)
        check(status == 401, "login with the wrong password is rejected")
        status, headers, data = client.json("POST", "/api/auth/login", {"email": "admin@example.com", "password": "password123"}, auth=False)
        login_cookie = cookie_from(headers)
        check(status == 200 and login_cookie and login_cookie != admin_cookie, "login issues a fresh session cookie")

        status, _, _ = client.json("POST", "/api/chat", {"text": "x"}, auth="cookie", headers={"Origin": "http://evil.example"})
        check(status == 403, "cross-origin cookie POST is rejected (CSRF)")
        status, _, data = client.json("POST", "/api/chat", {"text": "cookie hello", "session_id": "c1"}, auth="cookie",
                                      headers={"Origin": "http://127.0.0.1:%d" % api_port})
        check(status == 200 and data.get("reply", "").startswith("echo("), "same-origin cookie-authenticated chat works")

        status, _, data = client.json("POST", "/api/admin/users",
            {"email": "user@example.com", "password": "password123", "name": "Uma", "monthly_token_quota": 500}, auth="cookie")
        user_id = (data.get("user") or {}).get("id")
        check(status == 201 and user_id, "admin can create a regular user")
        status, headers, _ = client.json("POST", "/api/auth/login", {"email": "user@example.com", "password": "password123"}, auth=False)
        user_cookie = cookie_from(headers)
        check(status == 200 and user_cookie, "created user can log in")
        client.session_cookie = user_cookie
        status, _, _ = client.json("GET", "/api/admin/users", auth="cookie")
        check(status == 403, "regular user is denied admin endpoints")
        status, _, _ = client.json("GET", "/api/stats", auth="cookie")
        check(status == 403, "regular user cannot read /api/stats")

        # --- API keys ---------------------------------------------------
        status, _, data = client.json("POST", "/api/keys", {"name": "gateway", "rpm_limit": 0, "monthly_token_limit": 0}, auth="cookie")
        user_key = data.get("api_key")
        key_id = (data.get("key") or {}).get("id")
        check(status == 201 and user_key and user_key.startswith("mb_") and key_id, "user can create a personal API key")
        status, _, data = client.json("GET", "/api/keys", auth="cookie")
        check(status == 200 and len(data.get("keys") or []) == 1 and user_key not in json.dumps(data), "API key list hides the clear-text key")
        gw = Client(client.base, api_key=user_key)
        status, _, data = gw.json("GET", "/api/auth/me")
        check(status == 200 and data.get("source") == "api_key" and (data.get("user") or {}).get("id") == user_id,
              "personal API key authenticates as its owner")

        # --- knowledge base ---------------------------------------------
        client.session_cookie = admin_cookie
        status, _, data = client.json("POST", "/api/kb", {"name": "smoke-docs", "description": "smoke"}, auth="cookie")
        kb_id = (data.get("knowledge_base") or {}).get("id")
        check(status == 201 and kb_id, "knowledge base created")
        status, _, data = client.json("POST", "/api/kb/%d/documents" % kb_id,
                                      {"title": "fruit", "content": "Apples and oranges are tasty fruits."}, auth="cookie")
        check(status == 201 and (data.get("document") or {}).get("chunks", 0) >= 1, "document is chunked and indexed")
        status, _, data = client.json("POST", "/api/kb/%d/search" % kb_id, {"query": "apples oranges"}, auth="cookie")
        hits = data.get("hits") or []
        check(status == 200 and hits and hits[0]["title"] == "fruit" and hits[0]["mode"] == "keyword", "knowledge base search returns the matching chunk")
        status, _, data = client.json("GET", "/api/kb", auth="cookie")
        check(status == 200 and any(k["name"] == "smoke-docs" for k in data.get("knowledge_bases") or []), "knowledge base listing includes the new KB")

        # --- OpenAI-compatible gateway ----------------------------------
        status, _, data = gw.json("GET", "/v1/models")
        ids = [m.get("id") for m in data.get("data") or []]
        check(status == 200 and "smoke-model" in ids and "fake/smoke-model" in ids, "/v1/models lists provider models")
        status, _, data = gw.json("POST", "/v1/chat/completions",
            {"model": "smoke-model", "messages": [{"role": "user", "content": "hello gateway"}]})
        content = ((data.get("choices") or [{}])[0].get("message") or {}).get("content", "")
        check(status == 200 and data.get("object") == "chat.completion" and "hello gateway" in content
              and (data.get("usage") or {}).get("total_tokens") == 15, "non-streaming /v1/chat/completions returns an OpenAI completion")
        status, headers, body = gw.request("POST", "/v1/chat/completions",
            {"model": "smoke-model", "stream": True, "messages": [{"role": "user", "content": "stream gateway"}]})
        raw = body.decode("utf-8", "replace")
        check(status == 200 and "text/event-stream" in headers.get("Content-Type", "")
              and "chat.completion.chunk" in raw and "[DONE]" in raw, "streaming /v1/chat/completions emits SSE chunks and [DONE]")
        status, _, _ = gw.json("POST", "/v1/chat/completions",
            {"model": "unknown-model", "messages": [{"role": "user", "content": "hi"}]})
        check(status == 404, "unknown gateway model returns 404")

        # --- multimodal input + moderation ------------------------------
        status, _, _ = client.json("POST", "/api/chat", {"session_id": "img1", "text": "what is this",
                                                          "images": ["data:image/png;base64,AAAA"]})
        check(status == 200, "image input is accepted by /api/chat")
        with FakeLLM.lock:
            calls = list(FakeLLM.calls)
        parts = calls[-1]["messages"][-1].get("content")
        check(isinstance(parts, list) and any(p.get("type") == "image_url" for p in parts),
              "vision input is forwarded to the model as OpenAI content parts")
        status, _, data = client.json("POST", "/api/chat", {"text": "this is forbidden-smoke"})
        check(status == 400 and "审核" in (data.get("error") or ""), "banned words block the turn with a safe error")

        # --- quotas, usage reporting and pricing ------------------------
        client.session_cookie = admin_cookie
        status, _, _ = client.json("PATCH", "/api/admin/users/%d" % user_id, {"monthly_token_quota": 1}, auth="cookie")
        check(status == 200, "admin can set a user's monthly token quota")
        status, _, data = gw.json("POST", "/v1/chat/completions",
            {"model": "smoke-model", "messages": [{"role": "user", "content": "over quota"}]})
        check(status == 429 and (data.get("error") or {}).get("type") == "rate_limit_error", "monthly token quota is enforced with 429")
        status, _, _ = client.json("PATCH", "/api/admin/users/%d" % user_id, {"monthly_token_quota": 500}, auth="cookie")
        check(status == 200, "admin can restore the quota")

        status, _, data = client.json("GET", "/api/usage/summary?days=7&all=1", auth="cookie")
        totals = data.get("totals") or {}
        check(status == 200 and totals.get("requests", 0) >= 2 and totals.get("total_tokens", 0) >= 30
              and len(data.get("by_model") or []) >= 1, "usage summary aggregates gateway calls")
        check(totals.get("cost_micros", 0) > 0 and totals.get("cost_usd", 0) > 0, "usage cost is computed from configured pricing")
        status, _, data = client.json("GET", "/api/usage/events?limit=10&all=1", auth="cookie")
        check(status == 200 and any(e.get("bot") == "openai-gateway" for e in data.get("events") or []), "gateway calls are recorded as usage events")
        status, _, data = client.json("GET", "/api/pricing", auth="cookie")
        check(status == 200 and "smoke-model" in (data.get("pricing") or {}), "/api/pricing exposes configured prices")

        status, _, data = client.json("GET", "/api/admin/audit?limit=100", auth="cookie")
        actions = {e.get("action") for e in data.get("entries") or []}
        check(status == 200 and {"auth.register", "auth.login", "admin.user.create", "apikey.create"} <= actions, "audit log records security actions")

        status, _, _ = client.json("DELETE", "/api/keys/%d" % key_id, auth="cookie")
        check(status == 200, "admin can revoke a user's API key")
        status, _, _ = gw.json("GET", "/api/bots")
        check(status == 401, "revoked API key is rejected")
        status, _, _ = client.json("DELETE", "/api/admin/users/%d" % user_id, auth="cookie")
        check(status == 200, "admin can disable a user")
        status, _, _ = client.json("POST", "/api/auth/login", {"email": "user@example.com", "password": "password123"}, auth=False)
        check(status == 403, "disabled user cannot log in")

        # --- DingTalk webhook ------------------------------------------
        hook_url = "http://127.0.0.1:%d/hook" % hook_port
        payload = {
            "msgtype": "text", "text": {"content": "hello dingtalk"},
            "msgId": "smoke-msg-1", "conversationId": "cid-smoke", "conversationType": "1",
            "senderId": "u1", "senderNick": "tester", "isInAtList": True,
            "sessionWebhook": hook_url,
            "sessionWebhookExpiredTime": int((time.time() + 3600) * 1000),
        }
        req = urllib.request.Request(
            "http://127.0.0.1:%d/webhook/dingtalk" % webhook_port,
            data=json.dumps(payload).encode("utf-8"),
            headers=dict(ding_headers(), **{"Content-Type": "application/json"}),
            method="POST",
        )
        with urllib.request.urlopen(req, timeout=10) as resp:
            check(resp.status == 200, "signed DingTalk callback is accepted")
        deadline = time.time() + 10
        got = None
        while time.time() < deadline:
            with HookReceiver.lock:
                if HookReceiver.messages:
                    got = HookReceiver.messages[-1]
                    break
            time.sleep(0.1)
        check(got is not None, "DingTalk reply is delivered to the sessionWebhook")
        check("echo(2): hello dingtalk" in json.dumps(got, ensure_ascii=False), "DingTalk reply carries the bot answer")

        # bad signature rejected
        bad = urllib.request.Request(
            "http://127.0.0.1:%d/webhook/dingtalk" % webhook_port,
            data=b"{}", headers={"timestamp": "1", "sign": "bad", "Content-Type": "application/json"}, method="POST",
        )
        try:
            urllib.request.urlopen(bad, timeout=5)
            raise AssertionError("bad DingTalk signature should be rejected")
        except urllib.error.HTTPError as e:
            check(e.code == 401, "DingTalk callback with stale/forged signature is rejected")

        # --- -check flag ------------------------------------------------
        res = subprocess.run([binary, "-config", cfg_path, "-check"], capture_output=True, text=True, timeout=15)
        check(res.returncode == 0 and "config ok" in res.stdout, "-check validates the config and exits 0")

        print("\nSMOKE OK")
        ok = True
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            proc.kill()
        log_file.close()
        llm_srv.shutdown()
        hook_srv.shutdown()
        if not ok:
            print("\n--- server log ---")
            with open(log_path, "r", encoding="utf-8", errors="replace") as f:
                print(f.read()[-4000:])
        import shutil
        shutil.rmtree(workdir, ignore_errors=True)
    return 0 if ok else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except AssertionError as exc:
        print("FAIL  %s" % exc)
        sys.exit(1)
