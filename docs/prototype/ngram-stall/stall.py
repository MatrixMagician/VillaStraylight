#!/usr/bin/env python3
"""#523 repro: the request sequence that stalls a slot on rocm-10.0 build 12881 under --spec-type ngram-mod.
warmup, the same code prompt x5 (variant suffix), then prose x5. Non-streamed, temperature 0, max_tokens 512,
cache_prompt false, enable_thinking false. A request that does not answer within TIMEOUT seconds is a STALL.
Exit 0 = CLEAN (all 10 answered), 3 = STALL."""
import json, os, sys, time, urllib.request
TIMEOUT = int(os.environ.get("STALL_TIMEOUT", "240"))
TEMP = float(os.environ.get("STALL_TEMP", "0"))  # 0 is the #523 repro; >0 probes the temp-0 checkpoint-replay path
ROUNDS = int(os.environ.get("STALL_ROUNDS", "1"))  # 2 repeats both loops, so round 2 replays prompts the server has served
KEY = next(l.split("=", 1)[1].strip() for l in open(os.path.expanduser("~/.config/villa/inference/llama.env")) if l.startswith("LLAMA_API_KEY"))
def call(body, timeout):
    r = urllib.request.Request("http://127.0.0.1:8080/v1/chat/completions", json.dumps(body).encode(), {"Content-Type": "application/json", "Authorization": "Bearer " + KEY})
    return json.load(urllib.request.urlopen(r, timeout=timeout))
CODE = "Write a complete Go program implementing an LRU cache with generics, a doubly linked list, Get/Put/Delete, and table-driven tests. Output only code."
PROSE = "Explain in detail how a rootless Podman container gets its network namespace and how traffic reaches the host, in about 600 words."
call({"messages": [{"role": "user", "content": "hi"}], "max_tokens": 8, "temperature": 0}, 600)
for label, prompt in (("code", CODE), ("prose", PROSE)) * ROUNDS:
    for i in range(5):
        t0 = time.time()
        try:
            j = call({"messages": [{"role": "user", "content": f"{prompt} (variant {i})"}], "max_tokens": 512, "temperature": TEMP,
                      "cache_prompt": False, "chat_template_kwargs": {"enable_thinking": False}}, TIMEOUT)
        except Exception as e:
            print(f"{label} {i}: NO ANSWER after {time.time()-t0:.0f}s ({e!r:.80})"); print("VERDICT STALL"); sys.exit(3)
        t = j.get("timings", {}); out = j["choices"][0]["message"].get("content") or ""
        acc = f" draft_accept={t['draft_n_accepted']/t['draft_n']:.2f}" if t.get("draft_n") else ""
        print(f"{label} {i}: {time.time()-t0:.1f}s gen={t.get('predicted_n')} tg={t.get('predicted_per_second',0):.1f} t/s{acc} chars={len(out)}", flush=True)
        if i == 0: print("   head:", out[:120].replace("\n", " | "))
print(f"VERDICT CLEAN (temp={TEMP} rounds={ROUNDS})")
