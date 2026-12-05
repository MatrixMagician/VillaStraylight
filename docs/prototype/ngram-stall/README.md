# The n-gram stall sequence

A maintainer check for a candidate `rocm-10.0` digest (`docs/RELEASING.md`, step 4).
It is the request sequence that stalls a `llama-server` slot under
`--spec-type ngram-mod` on llama.cpp builds 11430 (#459) and 12881 (#523).

`villa bench` does not replace it. Build 12881 answered 12 bench requests under
ngram-mod on 2026-11-30 and was vetted, and it stalls on this sequence every time.

## What it sends

One 8-token warmup, the same Go LRU-cache prompt five times with a ` (variant N)`
suffix, then a 600-word prose prompt five times with the same suffix. Each request
is non-streamed, with `temperature 0`, `max_tokens 512`, `cache_prompt false` and
`enable_thinking false`. A request that does not answer within 240 s is a stall.

- `STALL_ROUNDS=2` sends both loops twice, so the second round replays prompts the
  server has already served.
- `STALL_TEMP=0.7` changes the temperature.
- `STALL_TIMEOUT` changes the 240 s.

## How to run it

Against a candidate digest, with the stack down (`villa down`), because the scratch
server needs port 8080 and the GPU:

```bash
docs/prototype/ngram-stall/run.sh b13000-r1 sha256:<digest> <model>.gguf <log dir>
```

Each call starts a fresh server with `villa-llama`'s flags, so each is an
independent trial. Exit 0 is clean, 3 is a stall, 2 means the server did not come up.

Against the live unit, after `villa up` on the candidate:

```bash
STALL_ROUNDS=2 python3 -I docs/prototype/ngram-stall/stall.py
```

## Measured on 2026-12-05

Dev host, gfx1151, kernel 7.3.6-300.fc45, `Qwen3.6-35B-A3B-Abliterated-Heretic-Q6_K`,
ctx 131072.

| Build | Temperature | Rounds | Trials | Result |
|---|---|---|---|---|
| 12881 (`779b413a6`, `sha256:5fcbd4a8…`) | 0 | 1 | 4 | 4 stalled, each on a prose request |
| 12881 | 0.7 | 1 | 2 | 2 clean |
| 13000 (`8b8de44c2`, `sha256:7f6a1a4a…`) | 0 | 1 | 6 | 6 clean |
| 13000 | 0 | 2 | 2 | 2 clean |
| 13000 | 0.7 | 2 | 1 | 1 clean |
| 13000, the live `villa-llama` unit | 0 | 2 | 1 | 1 clean |

Two of the build 12881 trials at temperature 0 and one of the build 13000 trials
were run earlier the same day by a different script that sent the same ten requests.
The build 13000 one went on to send three more, each with a prompt of about 21,000
tokens.

All four build 12881 stalls stopped at the same server state. The last log line is
`spec begin: ngram_mod occupancy = 2829/4194304`, after `created context checkpoint`,
and nothing follows until the client gives up. The GPU stays busy and the other
slots keep serving.

The cause is not confirmed. llama.cpp `a14280f11` ("server : avoid re-verifying
tokens on checkpoint replay at temp 0") lies between the two builds and matches
what was measured: the stall needs temperature 0, and it is gone on build 13000.
No build between the two was run, so this is an inference from the commit range.
