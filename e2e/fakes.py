#!/usr/bin/env python3
"""Local stand-ins for the two outside services the end-to-end check would
otherwise use (e2e/run.sh, unless ONLINE=1):

- HolyArrs's metadata server: install sign-up, /readyz, and the TMDB reads for
  one show (tmdb 900077, season 1), shaped like HolyArrs's own test fake
  (app/tests/fakes/tmdb.mjs). HolyArrs reaches it through HOLYARRS_METADATA_URL
  with HOLYARRS_METADATA_SERVICE_ALLOW_LOCAL=true.
- A subtitle site, in the protocol of HolyArrs's "Lab subtitle site" (kind
  fake, offered with HOLYARRS_FLAGS=lab): /api/search and /api/download/{id}.
  It offers one made-up English subtitle for S01E04, with cues of made-up words
  every few seconds. The stub Whisper server answers with that subtitle's words,
  so its text needs no meaning.

Nothing here reaches out. Usage: fakes.py <port>
"""
import json, random, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlparse, parse_qs

PORT = int(sys.argv[1])
TOKEN = "e2e-made-up-install-token-0123456789"
SHOW = {"id": 900077, "name": "Night Ferry", "first_air_date": "2023-01-04", "original_language": "en",
        "overview": "Made up for the end-to-end check.", "status": "Ended", "episode_run_time": [42],
        "networks": [{"name": "Made-up TV"}], "external_ids": {"imdb_id": "tt9000077", "tvdb_id": 900077},
        "seasons": [{"season_number": 1, "name": "Season 1"}]}
EPISODES = ["Slipway", "Moorings", "Ballast", "Undertow", "Leeway", "Landfall"]
LENGTH_MS = 2146 * 1000


def made_up_srt():
    """A cue every 5-8 s of 4-7 made-up words, the same each run."""
    rnd = random.Random(900077)
    syl = [c + v for c in "bdfgklmnprstvz" for v in "aeiou"]
    vocab = sorted({"".join(rnd.choice(syl) for _ in range(rnd.randint(2, 3))) for _ in range(3000)})
    def ts(ms):
        return "%02d:%02d:%02d,%03d" % (ms // 3600000, ms // 60000 % 60, ms // 1000 % 60, ms % 1000)
    out, t, n = [], 20_000, 0
    while t < LENGTH_MS - 20_000:
        d = rnd.randint(1500, 3200)
        n += 1
        words = " ".join(rnd.choice(vocab) for _ in range(rnd.randint(4, 7)))
        out.append(f"{n}\r\n{ts(t)} --> {ts(t + d)}\r\n{words.capitalize()}.\r\n")
        t += d + rnd.randint(2500, 5000)
    return "\r\n".join(out)


SRT = made_up_srt().encode()
SUB = {"id": "e2e-s01e04-en", "language": "en", "hearing_impaired": False, "forced": False,
       "release": "Night.Ferry.S01E04.Undertow.1080p.WEBRip.x265-GRP", "title": "Night Ferry",
       "year": 2023, "season": 1, "episode": 4, "by_id": True, "uploader": "e2e", "trusted": True,
       "corrected": False, "downloads": 1, "format": "srt"}


def log(*a):
    print(time.strftime("%H:%M:%S"), *a, flush=True)


class H(BaseHTTPRequestHandler):
    def _send(self, code, body, ctype="application/json"):
        b = body if isinstance(body, bytes) else json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def _path(self):
        # HolyArrs puts its metadata calls under /metadata.
        u = urlparse(self.path)
        p = u.path[len("/metadata"):] if u.path.startswith("/metadata/") else u.path
        return p, parse_qs(u.query)

    def do_POST(self):
        p, _ = self._path()
        if p == "/v1/installations":
            log("sign-up")
            return self._send(201, {"schema_version": 1, "token": TOKEN})
        self._send(404, {"error": "no such route"})

    def do_GET(self):
        p, q = self._path()
        if p in ("/readyz", "/healthz", "/v1/readyz"):
            return self._send(200, {"ok": True})
        if p.startswith("/v1/tmdb/"):
            if self.headers.get("Authorization") != "Bearer " + TOKEN:
                return self._send(401, {"error": {"code": "unauthorized", "retry_after_seconds": 0}})
            t = p[len("/v1/tmdb"):]
            log("tmdb", t)
            if t == "/tv/900077":
                return self._send(200, SHOW)
            if t == "/tv/900077/season/1":
                return self._send(200, {"season_number": 1, "episodes": [
                    {"id": 900077100 + i, "season_number": 1, "episode_number": i, "name": n,
                     "air_date": "2023-01-%02d" % (i * 4), "runtime": 42} for i, n in enumerate(EPISODES, 1)]})
            if t == "/search/tv":
                return self._send(200, {"page": 1, "total_pages": 1, "results": [SHOW]})
            return self._send(404, {"status_message": "not found"})
        if p == "/api/search":
            log("subtitle search", {k: v[0] for k, v in q.items()})
            ok = (q.get("kind", [""])[0] == "episode" and q.get("season", [""])[0] == "1"
                  and "en" in q.get("lang", [""])[0].split(","))
            return self._send(200, {"results": [SUB] if ok else []})
        if p == "/api/download/" + SUB["id"]:
            log("subtitle download")
            return self._send(200, SRT, "application/x-subrip")
        log("404", p)
        self._send(404, {"error": "no such route"})

    def log_message(self, *a):
        pass


log("fakes on", PORT, "with", SRT.count(b"-->"), "cues")
ThreadingHTTPServer(("0.0.0.0", PORT), H).serve_forever()
