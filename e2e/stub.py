#!/usr/bin/env python3
"""Stub Whisper server for the end-to-end check (e2e/run.sh). Never a real ASR.

The plugin uploads windows as .mka files whose audio blocks are byte copies of
the video's packets. The stub finds the first and last block in the video by
their bytes (packet table from ffprobe: pts_time,size,pos), and answers with the
words of the subtitle beside the video in that span, moved SHIFT seconds later.

Usage: stub.py <port> <video.mkv> <packets.csv> <shift seconds>
"""
import csv, glob, json, os, re, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT, VIDEO, PACKETS, SHIFT = int(sys.argv[1]), sys.argv[2], sys.argv[3], float(sys.argv[4])
KEY = 24


def log(*a):
    print(time.strftime("%H:%M:%S"), *a, flush=True)


INDEX = {}
with open(VIDEO, "rb") as v:
    for t, size, pos in csv.reader(open(PACKETS)):
        if int(size) < KEY:
            continue
        v.seek(int(pos) + 4)
        k = v.read(KEY)
        INDEX[k] = None if k in INDEX else float(t)  # a repeated key names nothing
log("indexed", len(INDEX), "packets")


def vint(b, i, keep_marker=False):
    first = b[i]
    n = 1
    while n <= 8 and not first & (0x80 >> (n - 1)):
        n += 1
    val = first if keep_marker else first & (0xFF >> n)
    for x in b[i + 1:i + n]:
        val = val << 8 | x
    return val, i + n, n


def blocks(b):
    """Yields the frame data of each SimpleBlock in the plugin's .mka."""
    i = b.find(b"\x1f\x43\xb6\x75")
    while 0 <= i < len(b):
        eid, j, _ = vint(b, i, keep_marker=True)
        size, j, n = vint(b, j)
        if eid == 0x1F43B675:  # cluster: step inside
            i = j
            continue
        if eid == 0xA3:
            _, k, _ = vint(b, j)  # track number
            yield b[k + 3:j + size]
        i = j + size


def srt_cues():
    stem = os.path.splitext(VIDEO)[0]
    files = sorted(glob.glob(glob.escape(stem) + "*.srt"), key=os.path.getmtime)
    if not files:
        return [], None
    txt = open(files[-1], encoding="utf-8-sig", errors="replace").read().replace("\r\n", "\n")
    cues = []
    for m in re.finditer(r"(\d+):(\d+):(\d+)[,.](\d+)\s*-->\s*(\d+):(\d+):(\d+)[,.](\d+)[^\n]*\n(.*?)(?:\n\s*\n|\Z)", txt, re.S):
        g = [int(x) for x in m.groups()[:8]]
        a = g[0] * 3600 + g[1] * 60 + g[2] + g[3] / 1000
        b = g[4] * 3600 + g[5] * 60 + g[6] + g[7] / 1000
        text = re.sub(r"<[^>]+>|\{[^}]+\}", "", m.group(9)).replace("\n", " ").strip()
        if text:
            cues.append((a, b, text))
    return cues, files[-1]


def answer(data):
    times = [INDEX.get(f[:KEY]) for f in blocks(data)]
    found = [(i, t) for i, t in enumerate(times) if t is not None]
    if not found:
        raise ValueError(f"none of {len(times)} blocks found in the video")
    i0, t0 = found[0]
    i1, t1 = found[-1]
    frame = (t1 - t0) / (i1 - i0) if i1 > i0 else 0.021333
    start = t0 - i0 * frame
    dur = len(times) * frame
    cues, src = srt_cues()
    segs = []
    for a, b, text in cues:
        a2, b2 = a + SHIFT - start, b + SHIFT - start
        if a2 < 0 or b2 > dur:
            continue
        ws = text.split()
        step = (b2 - a2) / len(ws)
        words = [{"start": round(a2 + i * step, 3), "end": round(a2 + (i + 1) * step - 0.02, 3),
                  "word": " " + w, "probability": 0.95} for i, w in enumerate(ws)]
        segs.append({"start": round(a2, 3), "end": round(b2, 3), "text": " " + text, "words": words,
                     "no_speech_prob": 0.01, "avg_logprob": -0.2})
    log(f"window {dur:.1f} s at {start:.2f} s ({len(found)}/{len(times)} blocks found), "
        f"{len(segs)} lines from {os.path.basename(src) if src else 'no srt'}")
    return {"language": "en", "language_probability": 0.99, "duration": dur, "video_duration_sec": dur,
            "segments": segs, "text": " ".join(s["text"] for s in segs)}


class H(BaseHTTPRequestHandler):
    def _send(self, code, body, ctype="application/json"):
        b = body.encode() if isinstance(body, str) else body
        self.send_response(code); self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)

    def do_GET(self):
        p = self.path.split("?")[0]
        log("GET", self.path)
        if p == "/asr":
            return self._send(200, "ready", "text/plain")
        if p == "/status":
            return self._send(200, json.dumps({"version": "stub", "build": "stub", "scheduler": {"active": 0, "queued": 0}, "tasks": []}))
        self._send(404, "{}")

    def do_POST(self):
        p = self.path.split("?")[0]
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        m = re.search(r"boundary=\"?([^\";]+)", self.headers.get("Content-Type", ""))
        part = m and next((x for x in body.split(b"--" + m.group(1).encode()) if b'name="audio_file"' in x), None)
        if not part:
            return self._send(400, '{"detail":"no audio_file part"}')
        data = part.split(b"\r\n\r\n", 1)[1].rsplit(b"\r\n", 1)[0]
        log(f"POST {self.path} {len(data)} bytes")
        if p == "/detect-language":
            return self._send(200, json.dumps({"detected_language": "english", "language_code": "en", "confidence": 0.99}))
        if p != "/asr":
            return self._send(404, "{}")
        try:
            self._send(200, json.dumps(answer(data)))
        except Exception as e:  # noqa: BLE001 - a stub reports any failure as a 500
            log("error", repr(e)); self._send(500, json.dumps({"detail": str(e)}))

    def log_message(self, *a):
        pass


ThreadingHTTPServer(("0.0.0.0", PORT), H).serve_forever()
