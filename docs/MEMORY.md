# Memory & Knowledge

VillaStraylight wires Open WebUI's **native Memory** and **RAG (document knowledge)**
to a strictly-local vector stack: `villa-qdrant` (the vector store), `villa-embed`
(a dedicated llama-server embedding the `nomic-embed-text-v1.5` model, 768-dim) and
`villa-rerank` (a second llama-server on the same image, scoring each query against
its candidate chunks with `bge-reranker-v2-m3`; see
[Hybrid search and the reranker](#hybrid-search-and-the-reranker)) and
`villa-extract` (Apache Tika with OCR, turning an uploaded document into the text
that gets embedded; see [Document extraction](#document-extraction)).
`villa-embed` and `villa-rerank` run on the CPU: their units get no GPU device.
Their pinned image is the `vulkan-radv` tag of the kyuz0 Strix Halo toolbox, used
for its `llama-server` binary. The tag is the image's name, not a GPU runtime
(ADR-0048). Memory
is **off by default** and opt-in per install. When you enable it, `villa` regenerates
the Open WebUI container unit with the memory/RAG environment block (see
[Offline-lockdown environment](#offline-lockdown-environment)) and reconciles the stack.

Everything in this document runs **on the box**: the assistant remembers facts and
answers from your uploaded documents with **zero data leaving the host**. The runtime
proof of that claim is [`villa verify memory`](#proving-zero-outbound-with-villa-verify-memory).

> **Enabling memory.** Set `memory_enabled=true` in `config.toml` and run
> `villa install`. It is a hand-edited key by design: the guided install does not
> prompt for it and `villa config set` does not write it, so the memory stack is
> never turned on as a side effect of another command. With memory off
> the rendered stack is byte-identical to one that never had the feature; nothing
> changes until you opt in.

---

## What the memory stack gives you

| Capability | Backed by | Requirement |
|------------|-----------|-------------|
| Remember a user-stated fact across separate chats | OWUI native Memory (`ENABLE_MEMORIES=True`) | MEM-01 |
| Explicitly save a message / fact to Memory | OWUI native Memory | MEM-02 |
| Automatic LLM-assisted memory extraction (opt-in) | Native Function Calling / community filter | MEM-03 |
| View, edit, delete stored memories; a deleted memory stops being injected | OWUI native Memory | MEM-04 |
| Upload a document and get a **cited** answer from it | OWUI native RAG → `villa-embed` + Qdrant | KB-01/02/03 |
| Runtime proof that retrieval reaches **no external host** | `villa verify memory` | PRIV-05 |

`villa` integrates these OSS features; it does not rebuild them. The control plane only
wires the environment and proves the privacy boundary.

---

## Personalized memory: save, recall, view/edit/delete

Open the chat UI at `http://127.0.0.1:3000`.

### Save a fact (MEM-02)

Memory is **manual** by default. You add a memory in one of two ways:

- **Per-message:** tell the assistant a fact, then use the message action to save it
  to Memory.
- **Directly:** *Settings → Personalization → Memory* → add a memory.

### Recall across chats (MEM-01)

Open a **new** chat and ask something that depends on the saved fact. The stored memory
is injected into the conversation context, so the assistant answers using it without you
restating it. Memory injection is cross-chat by construction; it is not scoped to a
single conversation.

### View, edit, delete (MEM-04)

*Settings → Personalization → Memory* lists every stored memory. You can:

- **View** the full set of memories.
- **Edit** a memory: the edited text is what gets injected from then on.
- **Delete** a memory. A deleted memory stops being injected: open a fresh chat
  after deleting and confirm the assistant no longer uses it. (This is the SC#1 honesty
  property: deletion is real, not cosmetic.)

---

## Enabling automatic memory extraction

**Automatic LLM-assisted memory extraction is DEFAULT-OFF**, and `villa` keeps it off
deliberately.

**Why default-off (D-07).** Automatic extraction asks the model to decide, on every turn,
what is worth remembering and to call memory tools to store it. On a **small local model**
that proactive function-calling is **unreliable**: it produces noisy, missed, or wrong
memories. So `villa` ships with only the **manual** memory store enabled
(`ENABLE_MEMORIES=True`) and leaves the automatic path for you to turn on consciously.

**There is no environment toggle for auto-extraction.** Open WebUI's native automatic
memory is driven by one of two opt-in mechanisms rather than a single env var, and the
"default-off" guarantee is enforced simply by `villa` **not enabling either of them**:

1. **Native Function Calling (Agentic Mode), the built-in path.** Enable
   Native Function Calling for a model in *Workspace → Models → Edit*. With it on, the
   model is given memory tools (`add_memory`, `search_memories`, `replace_memory_content`,
   `delete_memory`, `list_memories`) and calls them proactively. This is the modern native
   auto-memory. It is **off unless you enable it per-model.**
2. **A community Filter Function (e.g. Adaptive Memory / Auto Memory).** Installed from the
   UI function library; it LLM-extracts and stores memories each turn. These are
   community-maintained, not a `villa` dependency, and are **off unless you install and
   enable one.**

> **Caveat: Native Function Calling changes RAG injection (keep it off for citations).**
> When Native Function Calling is **on**, attached knowledge is **no longer auto-injected**;
> the model has to call retrieval tools itself, and the deterministic, citation-bearing RAG
> path breaks. For reliable document answers **with citations** (see below), keep Native
> Function Calling **off**. If you turn on auto-extraction, do it knowing it can change how
> (and whether) knowledge documents are cited.

`ENABLE_PERSISTENT_CONFIG=False` does not need to (and cannot) force auto-extraction off:
the default state is already off, and no env exists to pin it. Enabling auto-extraction is
always an explicit, reversible user action.

---

## Uploading documents (knowledge) and getting cited answers

Document upload → chunk → embed → retrieve runs **entirely through the local stack**:
chunks are embedded by `villa-embed` (`RAG_EMBEDDING_ENGINE=openai` pointed at
`http://villa-embed:8080/v1`) and stored in `villa-qdrant` (`VECTOR_DB=qdrant`). **No cloud
embedding API is called and no model is downloaded at runtime**: the offline lockdown plus
the pre-staged local embedder remove that vector (KB-03 / PRIV-05).

To get a cited answer (KB-01/02):

1. **Create a Knowledge collection** and upload a document.
2. In a chat, **attach the collection** (or reference it with `#`) and ask a question whose
   answer is only in the uploaded document.
3. The answer is built from the **retrieved chunks** and shows **visible citations /
   sources**: citations are automatic in the standard RAG pipeline; no setting gates their
   display.

> Keep **Native Function Calling** and **Full Context Mode** **off** for this path: both
> bypass the standard chunk → retrieve → inject-with-citations pipeline.

---

## Offline-lockdown environment

When `memory_enabled=true`, `villa` appends the memory/RAG environment block below to the
generated `villa-openwebui.container` unit. These are **derived constants** rendered from
`config.toml`: you change them by changing `config.toml` (or upgrading `villa`), never by
hand-editing the unit. The block is byte-frozen by a golden test; it evolves append-only.

| Environment key | Value | What it enforces |
|-----------------|-------|------------------|
| `VECTOR_DB` | `qdrant` | Use the local Qdrant vector store (never ChromaDB, which posts PostHog telemetry). |
| `QDRANT_URI` | `http://villa-qdrant:6333` | Reach Qdrant by container-DNS on `villa-closed`; no host port. |
| `ENABLE_QDRANT_MULTITENANCY_MODE` | `True` | One tenant-partitioned collection (OWUI + Qdrant recommended layout); locked before any vector exists, flipping it later disconnects collections. |
| `QDRANT_COLLECTION_PREFIX` | `open-webui` | Stable collection-name prefix (substrate for the Phase-21 indexer / Phase-23 backup). |
| `RAG_EMBEDDING_ENGINE` | `openai` | Route embeddings to an OpenAI-compatible endpoint (here, the **local** `villa-embed`). |
| `RAG_OPENAI_API_BASE_URL` | `http://villa-embed:8080/v1` | The local embedder; no cloud API. |
| `RAG_OPENAI_API_KEY` | `sk-no-key-required` | Sentinel: the embedder on `villa-closed` needs no real key. |
| `RAG_EMBEDDING_MODEL` | `nomic-embed-text-v1.5` | The pre-staged 768-dim embedding model. |
| `RAG_EMBEDDING_QUERY_PREFIX` | `search_query:` | nomic query task-instruction prefix (optimal retrieval). |
| `RAG_EMBEDDING_CONTENT_PREFIX` | `search_document:` | nomic document task-instruction prefix (optimal retrieval). |
| `RAG_EMBEDDING_MODEL_AUTO_UPDATE` | `False` | Never auto-download / update the embedding model at runtime (offline lockdown). |
| `ENABLE_MEMORIES` | `True` | Enable the **manual** native Memory store + cross-chat injection (MEM-01/02/04). Does **not** enable auto-extraction. |
| `ENABLE_RAG_HYBRID_SEARCH` | `True` | Rendered only with `reranker = true` (ADR-0028). Retrieve candidates by BM25 **and** vector similarity, then rerank them. |
| `RAG_RERANKING_ENGINE` | `external` | Rendered with the key above. Send the candidates to an external reranker instead of loading a cross-encoder inside Open WebUI (which would download it). |
| `RAG_RERANKING_MODEL` | `bge-reranker-v2-m3` | The model name sent with each rerank request; `villa-rerank` serves exactly this one. |
| `RAG_EXTERNAL_RERANKER_URL` | `http://villa-rerank:8080/v1/rerank` | The local reranker by container-DNS; no host port. |
| `RAG_EXTERNAL_RERANKER_API_KEY` | `sk-no-key-required` | Sentinel: the reranker on `villa-closed` needs no real key. |
| `CONTENT_EXTRACTION_ENGINE` | `tika` | Rendered only with `extractor = true` (ADR-0033). Hand every non-text upload to the local Tika server instead of Open WebUI's own loaders, which cannot read a scanned PDF. |
| `TIKA_SERVER_URL` | `http://villa-extract:9998` | The local extractor by container-DNS; no host port. |
| `TIKA_SERVER_VERSION` | `3` | The request shape for a Tika 3 server (`PUT /tika/text`, reading `X-TIKA:content`). |
| `ENABLE_PERSISTENT_CONFIG` | `False` | **Load-bearing.** Without it, OWUI bakes RAG/memory settings into `webui.db` on first boot and then **ignores** the env; config drifts off `config.toml`. `False` makes the rendered env win, so **config stays the single source of truth**. |

These join the OWUI block's existing telemetry/offline kill-set (`ANONYMIZED_TELEMETRY=False`,
`DO_NOT_TRACK=True`, `SCARF_NO_ANALYTICS=True`, `OFFLINE_MODE=True`,
`ENABLE_VERSION_UPDATE_CHECK=False`, `HF_HUB_OFFLINE=1`, `WEBUI_AUTH=True`).

> **First-boot ordering matters.** Enabling memory on a previously-booted Open WebUI starts
> a fresh Qdrant store, and `ENABLE_PERSISTENT_CONFIG=False` makes the env win over any
> stale DB rows, so the rendered env is always authoritative after `villa install`.

Neither the memory env nor the proof opens a new published host port: Open WebUI keeps its
single loopback `PublishPort` (the chat UI on `127.0.0.1:3000`); Qdrant and the embedder are
container-DNS only. `villa status`'s loopback/privacy audit must stay green (D-11).

---

## Hybrid search and the reranker

Vector similarity alone ranks a chunk by how much its wording resembles the
question. A chunk that answers in other words ("The first cars crossed on 28 May
1937" for "When did the bridge open to traffic?") can rank below chunks that merely
share the question's vocabulary, and only the top few reach the model. With the
reranker on, Open WebUI retrieves candidates by BM25 and by vector similarity, sends
the query and every candidate to `villa-rerank`, and keeps the chunks the
cross-encoder scores highest (ADR-0028).

`villa-rerank` is rendered when `memory_enabled = true` **and** `reranker = true`.
`villa install` writes the second key once it has staged the reranker's weights
(`bge-reranker-v2-m3-Q8_0.gguf`, 606 MB, pulled like the nomic shard), because
Open WebUI answers a query with **no documents at all** when its reranker does not
answer, so a config must never point it at a unit that is not there. A memory-on
install that predates the key keeps the stack it had until `villa install` runs
again. To opt out, set `reranker = false` by hand and run `villa up`; the next
`villa install` turns it back on.

The unit serves one query-plus-chunk pair per batch and refuses a pair over 1024
tokens. The embedder bounds every chunk to 512 tokens at upload, so no admitted
chunk can reach that bound. The reservation is 2 GiB, measured on the dev host at
these flags; `villa recommend` lists it as the `reranker` row.

`villa eval` carries two `rerank` cases chosen so that the embedder ranks the
answer low and the reranker ranks it first; they are skipped with "reranker off"
when the gate is off.

---

## Document extraction

Open WebUI reads an uploaded PDF with pypdf and a DOCX with python-docx. A scanned
PDF has no text layer, so pypdf returns nothing and the upload is refused with
"The content provided is empty"; the document never reaches Qdrant. With the
extractor on, every non-text upload is sent to `villa-extract`, an Apache Tika 3.3.1
server with tesseract OCR, and the text it returns is what gets chunked and embedded
(ADR-0033). Plain-text files still bypass it inside Open WebUI.

`villa-extract` is rendered when `memory_enabled = true` **and** `extractor = true`.
`villa install` writes the second key when memory is on, so a memory-on install that
predates the key keeps the stack it had until `villa install` runs again. To opt
out, set `extractor = false` by hand and run `villa up`; the next `villa install`
turns it back on. The unit has no weights to stage: its image
(`docker.io/apache/tika:3.3.1.0-full`, 863 MB, pinned by digest as the `extractor`
component) is pulled at first start. It publishes no port, mounts nothing, runs as
the image's unprivileged user, joins `villa-closed` only (ADR-0036), and needs no
network to start or to extract: it was measured with none.

The unit caps both of Tika's JVMs at a 1 GiB heap. The reservation is 2 GiB, which
is that cap plus what the JVM and up to three OCR processes hold outside it; the
measured peak was 1245 MiB under three concurrent 20-page scans. `villa recommend`
lists it as the `extractor` row. OCR runs at about two seconds a 200-dpi page, and
Tika gives one parse 120 s before it restarts the parser, so a single upload of more
than about sixty scanned pages fails; split it.

The engine was chosen by measurement over Tika 4.1 and Docling: on an image-only
PDF, a 60-row table PDF and a DOCX, run end to end through Open WebUI at the pinned
digest, Tika 3.3 was the only engine that both read the scan and kept a table row on
one line in a retrieved chunk (the ADR has the table). `villa eval` carries the
three documents as `extract` cases that require the fact in the extracted text; they
are skipped with "extractor off" when the gate is off.

---

## Proving zero-outbound with `villa verify memory`

Install-time green is **not** sufficient for the privacy claim: the headline guarantee is a
**runtime** assertion. `villa verify memory` drives the **real** RAG path (upload → embed →
retrieve → cite) and asserts no external host is reached, using a **negative control** that
**must fail**.

### Host-egress precondition (required)

`villa verify memory` pairs the real upload-and-cite drive with a **negative-control external
probe** (a `curl` to a public host such as `https://huggingface.co/` over `villa.network`)
that **MUST fail**. For that control to be meaningful, the host's outbound to the public
internet must be **blocked for the duration of the run**:

- Block host egress with a **deny-all egress firewall rule** (firewalld / nftables) or an
  **offline NIC** for the length of the run, and/or rely on the self-contained
  `podman run --network villa <img> curl https://huggingface.co/` probe that must fail.
- This precondition is **operator-supplied**: the host firewall is not under `villa`'s
  control. (See the per-phase `user_setup`: *block host outbound for the duration of the
  `villa verify memory` run on gfx1151*.)

### Running it

```bash
villa verify memory
```

- **Gated:** with memory **off**, there is nothing to verify and the command exits `0`.
- **PASS** (memory on, egress blocked): the **negative control failed** (egress proven
  blocked, not a false-green) **AND** the real upload → embed → retrieve → cite path
  completed (the planted fact **and** a citation were returned).
- **FAIL** (`exitBlocked`, refuse-with-remediation): the external probe could not run, or an
  external host **was** reachable, or the upload/retrieve/cite drive did not complete. A
  silent skip or unevaluable result is a **FAIL**, never a false-green
  (honesty-by-construction).

### Confirming the negative control is real

To prove the gate is not vacuous, temporarily **un-block egress** and re-run: `villa verify
memory` **MUST now FAIL** the negative control (the external host became reachable). Re-block
egress before final sign-off. A negative control that always passes proves nothing.

---

## Indexing past conversations with `villa recall`

`villa recall index` turns your **chat history** into searchable knowledge: every chat
(archived included) is rendered to a role-labeled transcript and indexed into a
villa-managed Knowledge collection (the literal name is `Villa Recall — Past Conversations`) through
Open WebUI's own chunk → embed (`villa-embed`) → Qdrant pipeline. New chats can then
retrieve what you discussed weeks ago **by meaning**, with citations. Strictly local:
the indexer talks to Open WebUI over the existing loopback port only. **No new host
port, no new outbound path.**

### Prerequisite

The recall verbs require the memory stack: set `memory_enabled=true` in `config.toml`
and run `villa install` first. With memory off, **both** `recall index` and
`recall status` refuse with remediation and exit `1`: an explicit index request is
never silently no-opped (unlike `villa verify memory`, where memory-off legitimately
means "nothing to verify").

### Running the indexer

```bash
villa recall index            # incremental: only new/changed/deleted chats
villa recall index --rebuild  # clean-recreate: reset the collection, re-index everything
```

- **Incremental by default.** The indexer diffs the live chat list against
  `recall-state.json` and only touches chats that are new, changed, or deleted. A
  changed chat is **clean-replaced** (the old transcript file is removed, vectors
  included, before the re-render is uploaded), so stale and fresh content never
  coexist. Renames/pins/moves bump a chat's `updated_at`, so an occasional re-index of
  unchanged content is expected (correct, just redundant).
- **`--rebuild`** resets the collection **id-preservingly** (the model attachment
  survives) and re-indexes every chat from scratch; use it after suspected drift or an
  embedding change.
- **Failures resume.** State is persisted after **every** chat; a failed run keeps all
  completed work and names the failed step; re-run `villa recall index` to resume.
- Indexing is **sequential by design**: uploads serialize at `villa-embed` anyway, and
  parallelism would contend with the chat model on the shared GPU memory envelope.

### Reading `villa recall status`

```bash
villa recall status
```

Reports, honestly:

- `indexed`: how many chats the villa-side state records as indexed.
- `last index`: when the last run started/completed. A run that started but never
  completed renders as **PARTIAL**: its remainder is treated as stale, never as
  indexed.
- `stale`: new/changed/deleted counts versus the **live** chat list. If Open WebUI
  could not be evaluated (service down, listing failed), the stale count renders as
  the literal string `Unknown — could not evaluate`. Unknown is **not** "current", and it is never
  rendered as `0`.
- `retrieval`: whether the recall collection is attached to the served model (see
  below). Exit codes: `0` current + attached, `2` stale/Unknown/missing-attachment
  (a warning, not a failure), `1` only for the memory gate.

### How retrieval works, and the `villa model swap` gotcha

The index run ends by **attaching** the recall collection to the **served** model's
metadata (`meta.knowledge`), so Open WebUI injects retrieved past-chat content,
with citations, into **every new chat** server-side. No per-chat attaching needed;
the `#` collection reference remains available as a bonus, not the mechanism. The
attach step is read-merge-write: anything you've set on the model in the UI
(description, capabilities) is preserved.

> **After `villa model swap`, re-run `villa recall index`.** The attachment is keyed by
> the served model id; a swap serves a **new** id with **no** attachment row, so recall
> retrieval silently stops while the index still looks green. `villa recall status`
> surfaces this as `retrieval: MISSING`; run `villa recall index` (idempotent, fast
> when nothing is stale) to re-assert it.

> **Non-admin caveat.** At retrieval time Open WebUI silently skips a knowledge
> collection for users who are not an admin, the collection's owner, or grant-holders.
> The accounts on a villa box are admin today, so this is invisible, but if you add a
> non-admin Open WebUI user, recall retrieval will not apply to their chats.

### Privacy note: widened admin read scope

The indexer authenticates as the existing `villa-verify@localhost` **admin service
account** and reads **all human users' chats** via the Open WebUI admin API. On this
single-operator box, "all human users" is you (the service account's own chats are
excluded). This widens the service account's use from "drive the verify-memory smoke
test" to "read chat content for indexing", on the same strictly-local, loopback-only
posture: the token is held in memory only and never persisted, and the villa-side
`recall-state.json` stores **ids and timestamps only, never chat titles or content**.
The chat content itself only ever flows Open WebUI → `villa-embed` → Qdrant on the
private container network.

---

## Related

- [Configuration](CONFIGURATION.md): `config.toml`, the managed container env, and how units
  are regenerated from config.
- [Architecture](ARCHITECTURE.md): where `orchestrate`, the memory render path, and the
  proof seams live.
