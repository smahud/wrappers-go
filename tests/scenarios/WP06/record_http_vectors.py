#!/usr/bin/env python3
"""Records cors_vectors.json and router_vectors.json for WP06 (httpx).

Run from a scratch directory OUTSIDE the reference tree, with the interpreter of the reference runtime venv
(starlette 1.7.0, fastapi 0.142.2, the versions tests/constraints-verified.txt pins; design Q1 allows executing
it read-only). Set PYTHONDONTWRITEBYTECODE=1; nothing is written into /root/wrapper:

    $VENV/bin/python record_http_vectors.py cors   > cors_vectors.json
    $VENV/bin/python record_http_vectors.py router > router_vectors.json

Only the installed fastapi/starlette libraries are exercised, with the SAME middleware arguments the
wrappers pass (nvidia-python/src/main.py:5354-5361, nous/src/main.py:3218-3225, openrouter/src/main.py:831-844).
"""
import json
import sys

from fastapi import FastAPI
from fastapi.middleware.cors import CORSMiddleware
from fastapi.testclient import TestClient

REGEX = r'https?://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?$'


def cors_app(kind):
    app = FastAPI()

    @app.get("/x")
    async def get_x():
        return {"ok": True}

    @app.post("/x")
    async def post_x():
        return {"ok": True}

    if kind in ("nvidia", "nous"):
        app.add_middleware(CORSMiddleware, allow_origin_regex=REGEX, allow_methods=['*'],
                           allow_headers=['*'], expose_headers=['*'], allow_credentials=True)
    else:
        origins = ['http://127.0.0.1', 'http://localhost', 'http://[::1]']
        if kind == "openrouter_custom":
            origins = ['https://dash.example.test', 'http://10.0.0.5:3000']
        app.add_middleware(CORSMiddleware, allow_origins=origins, allow_origin_regex=REGEX,
                           allow_methods=["*"], allow_headers=["*"],
                           expose_headers=["x-request-id", "x-process-time"])
    return app


ORIGINS = [
    "http://localhost:3000", "https://127.0.0.1", "http://[::1]:8080", "http://localhost",
    "http://evil.com", "http://localhost.evil.com", "http://127.0.0.1.evil.com", "https://LOCALHOST",
    "http://localhost:", "http://localhost:80a", "http://10.0.0.5:3000", "https://dash.example.test",
    "null", "",
]
KEEP = ["access-control-allow-origin", "access-control-allow-credentials", "access-control-allow-methods",
        "access-control-allow-headers", "access-control-max-age", "access-control-expose-headers", "vary",
        "access-control-allow-private-network", "content-type"]


def snap(r):
    return {"status": r.status_code, "body": r.text,
            "headers": {k: r.headers[k] for k in KEEP if k in r.headers}}


def cors():
    out = []
    for kind in ("nvidia", "nous", "openrouter", "openrouter_custom"):
        c = TestClient(cors_app(kind))
        cases = []
        for origin in ORIGINS:
            h = {"Origin": origin}
            cases.append({"name": "simple GET " + origin, "method": "GET", "path": "/x", "headers": h,
                          "result": snap(c.request("GET", "/x", headers=h))})
            for acrm in ("POST", "GET", "post", "TRACE"):
                h = {"Origin": origin, "Access-Control-Request-Method": acrm}
                cases.append({"name": "preflight %s %s" % (acrm, origin), "method": "OPTIONS", "path": "/x",
                              "headers": h, "result": snap(c.request("OPTIONS", "/x", headers=h))})
        extra = [
            {"Origin": "http://localhost", "Access-Control-Request-Method": "POST",
             "Access-Control-Request-Headers": "authorization, content-type, x-custom"},
            {"Origin": "http://localhost", "Access-Control-Request-Method": "POST",
             "Access-Control-Request-Headers": ""},
            {"Origin": "http://localhost", "Access-Control-Request-Method": "POST",
             "Access-Control-Request-Private-Network": "true"},
            {"Origin": "http://evil.com", "Access-Control-Request-Method": "TRACE",
             "Access-Control-Request-Headers": "x-a", "Access-Control-Request-Private-Network": "true"},
            {"Access-Control-Request-Method": "POST"},
            {"Origin": "http://localhost"},
        ]
        for h in extra:
            cases.append({"name": "preflight extra " + json.dumps(h, sort_keys=True), "method": "OPTIONS",
                          "path": "/x", "headers": h, "result": snap(c.request("OPTIONS", "/x", headers=h))})
        h = {}
        cases.append({"name": "no origin", "method": "GET", "path": "/x", "headers": h,
                      "result": snap(c.request("GET", "/x", headers=h))})
        out.append({"kind": kind, "cases": cases})
    return {"cases": out}


def router():
    app = FastAPI()

    @app.get("/health")
    async def health():
        return {"ok": 1}

    @app.post("/v1/chat")
    async def chat():
        return {"ok": 1}

    @app.get("/v1/models/{mid:path}")
    async def models(mid: str):
        return {"mid": mid}

    @app.api_route("/multi", methods=["GET", "POST", "DELETE"])
    async def multi():
        return {"ok": 1}

    c = TestClient(app, base_url="http://127.0.0.1:9103")
    cases = []
    for m, p in [("GET", "/health"), ("HEAD", "/health"), ("POST", "/health"), ("GET", "/health/"),
                 ("GET", "/health/?a=b"), ("POST", "/v1/chat/"), ("GET", "/v1/chat"), ("GET", "/v1/chat/"),
                 ("GET", "/v1/models/a/b"), ("GET", "/v1/models/"), ("GET", "/v1/models"), ("PUT", "/v1/models/x"),
                 ("GET", "//health"), ("GET", "/nope"), ("GET", "/"), ("PATCH", "/multi"), ("GET", "/multi/")]:
        r = c.request(m, p, follow_redirects=False)
        allow = r.headers.get("allow")
        cases.append({"method": m, "path": p, "status": r.status_code, "body": r.text,
                      "allow": sorted(x.strip() for x in allow.split(",")) if allow else None,
                      "location": r.headers.get("location")})
    return {"redirect_slashes": True, "cases": cases}


if __name__ == "__main__":
    which = sys.argv[1]
    json.dump(cors() if which == "cors" else router(), sys.stdout, indent=1, sort_keys=True)
    print()
