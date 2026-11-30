// dashboard.js — the no-build vanilla-JS poll loop for the VillaStraylight control
// dashboard (D-01: no framework). It polls /api/status every ~2500ms, pauses when the
// tab is hidden (visibilitychange / D-05), renders the status strip + Health rows + verdict
// using the project's ready/loading/down/unknown + PASS/WARN/FAIL vocabulary, and on a
// failed poll keeps last-good values dimmed while showing the single global red
// connection banner (D-11), auto-clearing on reconnect. A typed-Unknown signal renders
// as a gray "unavailable" badge, never a fabricated value (D-06/D-11).
//
// Two panels ride a slower cadence than the tick: /api/journal costs a journalctl
// subprocess per request and /api/pins answers a question that changes almost never,
// so both are fetched on the first poll and every fifth one after it.
//
// Every value that came from the server or the network is written with textContent.
// There is no innerHTML and no template-literal HTML assembly anywhere in this file,
// including for values that "cannot" contain markup.

(function () {
  "use strict";

  var POLL_MS = 2500;
  var pollTimer = null;
  // SLOW_EVERY is how many ticks apart the expensive panels (pins, journal) run —
  // roughly 15s. slowTick counts polls, so 0 means both also run on the first one.
  var SLOW_EVERY = 5;
  var slowTick = 0;

  var banner = document.getElementById("connection-banner");
  var verdictEl = document.getElementById("overall-verdict");
  var healthRows = document.getElementById("health-rows");
  var healthBackend = document.getElementById("health-backend");
  var perfBody = document.getElementById("performance-body");
  var gpuBody = document.getElementById("gpu-body");
  var modelsBody = document.getElementById("models-body");
  var memoryPanel = document.getElementById("memory-panel");
  var memoryBody = document.getElementById("memory-body");
  var agentPanel = document.getElementById("agent-panel");
  var agentBody = document.getElementById("agent-body");
  var webSearchPanel = document.getElementById("web-search-panel");
  var webSearchBody = document.getElementById("web-search-body");

  // Update · Pins + Journal (the two panels on the fifth-poll cadence) and the two
  // data-driven footer slots.
  var pinsSerial = document.getElementById("pins-serial");
  var pinsLastCheck = document.getElementById("pins-lastcheck");
  var pinsBody = document.getElementById("pins-body");
  var journalBody = document.getElementById("journal-body");
  var footerOutbound = document.getElementById("footer-outbound");
  var footerHost = document.getElementById("footer-host");

  // Workspaces / Tasks (ticket #184) — read-only panels + task detail. No task
  // submission from the dashboard: the only writes here are approve/deny/cancel
  // on an existing task.
  var workspacesBody = document.getElementById("workspaces-body");
  var tasksBody = document.getElementById("tasks-body");
  var taskDetailPanel = document.getElementById("task-detail-panel");
  var taskDetailBody = document.getElementById("task-detail-body");
  var taskDetailActions = document.getElementById("task-detail-actions");
  var taskDetailClose = document.getElementById("task-detail-close");
  var narrationLog = document.getElementById("task-narration-log");
  var selectedTaskId = null;
  var taskEventSource = null;

  // Confirm-dialog elements (the single guarded write, D-08).
  var switchDialog = document.getElementById("switch-dialog");
  var switchTitle = document.getElementById("switch-dialog-title");
  var switchFit = document.getElementById("switch-dialog-fit");
  var switchConfirm = document.getElementById("switch-confirm");
  var switchCancel = document.getElementById("switch-cancel");

  // lastBackend holds the active backend name from the most recent /api/status poll
  // (report.backend). It is the SINGLE source of the Performance tok/s row's "(backend)"
  // label (D-01: identity lives in /api/status, never in /api/metrics). null/"" = unknown,
  // in which case the tok/s row appends no label and the Health badge reads "unavailable".
  var lastBackend = null;
  // lastQuant holds the LOADED row's quant from the most recent /api/models poll — the
  // only place the quant is exposed (the frozen /api/status contract carries model but
  // no quant). null = not yet observed, in which case the strip's model tile shows the
  // backend alone rather than a fabricated quant.
  var lastQuant = null;
  // cumulativeBox is the stable child container of #performance-body that holds the
  // cumulative-usage rows (USAGE-02 / D-10). It lives BESIDE the live tok/s rows in the
  // same Performance panel, but is owned by the /api/status poll (renderCumulativeUsage),
  // NOT by renderPerformance — which clears #performance-body on every /api/metrics poll.
  // renderPerformance re-appends this box after its clear so the two never clobber.
  var cumulativeBox = null;
  // cumulativeGroup wraps the box with its "Cumulative usage" label, so the label
  // survives renderCumulativeUsage clearing the box on every status poll.
  var cumulativeGroup = null;
  // switching holds the id of the model a switch is in-flight for (drives the row's
  // disabled "Switching…" state until polling shows the new model loaded). null = idle.
  var switching = null;
  // pendingModel is the row the open dialog would switch to (set on Switch click).
  var pendingModel = null;
  // lastFocus is the control to restore focus to when the dialog closes (a11y).
  var lastFocus = null;

  // --- Small DOM helpers --------------------------------------------------

  // mutedP returns a <p class="muted"> with the given text (empty/degraded copy).
  function mutedP(text) {
    var p = document.createElement("p");
    p.className = "muted";
    p.textContent = text;
    return p;
  }

  // eyebrowP returns a section micro-label carrying the design's └─ prefix. The glyph
  // is decoration, so it is aria-hidden: a screen reader must not announce a corner
  // bracket before the label it decorates.
  function eyebrowP(text) {
    var p = document.createElement("p");
    p.className = "eyebrow";
    var glyph = document.createElement("span");
    glyph.className = "gl";
    glyph.setAttribute("aria-hidden", "true");
    glyph.textContent = "└─";
    p.appendChild(glyph);
    p.appendChild(document.createTextNode(text));
    return p;
  }

  // metricRow renders one "label  value" line; the value is monospace tabular-nums
  // (.metric-value CSS) so the 2–3s poll never reflows the layout (Typography note).
  function metricRow(label, value) {
    var row = document.createElement("div");
    row.className = "metric-row";
    var l = document.createElement("span");
    l.className = "metric-label";
    l.textContent = label;
    var v = document.createElement("span");
    v.className = "metric-value";
    v.textContent = value;
    row.appendChild(l);
    row.appendChild(v);
    return row;
  }

  // fmtBytes renders a byte count as GiB with one decimal (tabular-friendly).
  function fmtBytes(n) {
    return (n / (1024 * 1024 * 1024)).toFixed(1) + " GiB";
  }

  // groupThousands renders an integer token count with thousands separators (e.g.
  // 1284907 → "1,284,907") for the cumulative-usage rows (UI-SPEC value format). It
  // renders in the existing .metric-value mono tabular-nums class, so the grouped number
  // never reflows across the poll. Counts only — never a rate, never a fabricated 0.
  // fmtGiBNum renders the bare GiB figure with no unit suffix, for the strip's memory
  // tile where the used/envelope pair shares one unit — "25.2 GiB / 124.0 GiB" wraps in
  // a quarter-width tile, "25.2 / 124.0 GiB" does not.
  function fmtGiBNum(n) {
    return (n / (1024 * 1024 * 1024)).toFixed(1);
  }

  function groupThousands(n) {
    return Number(n).toLocaleString("en-US");
  }

  // ensureCumulativeBox lazily creates the stable #cumulative-usage child of
  // #performance-body and returns it. It is created ONCE and re-used; renderPerformance
  // re-appends it after clearing the live rows so the cumulative block survives the
  // /api/metrics re-render (D-10: cumulative rides the /api/status poll, additive).
  function ensureCumulativeBox() {
    if (!perfBody) { return null; }
    if (!cumulativeGroup) {
      cumulativeGroup = document.createElement("div");
      cumulativeGroup.className = "cumulative-group";
      cumulativeGroup.appendChild(eyebrowP("Cumulative usage"));
      cumulativeBox = document.createElement("div");
      cumulativeBox.id = "cumulative-usage";
      cumulativeGroup.appendChild(cumulativeBox);
    }
    if (cumulativeGroup.parentNode !== perfBody) {
      perfBody.appendChild(cumulativeGroup);
    }
    return cumulativeBox;
  }

  // --- Vocabulary mapping -------------------------------------------------

  // healthClass maps the shared HealthState (ready/loading/down/unknown) to a
  // dot/badge variant. loading/unknown → warn/unknown (never a confident value).
  function healthClass(health) {
    switch (health) {
      case "ready": return "ready";
      case "down": return "down";
      case "loading": return "warn";
      default: return "unknown"; // "unknown" or anything unexpected → typed-Unknown
    }
  }

  // healthLabel is the human badge text for a HealthState.
  function healthLabel(health) {
    switch (health) {
      case "ready": return "ready";
      case "down": return "down";
      case "loading": return "loading";
      default: return "unavailable";
    }
  }

  // overallClass maps the worst-wins overall verdict (PASS/WARN/FAIL strings from
  // status.Aggregate) to a badge variant.
  function overallClass(overall) {
    switch ((overall || "").toUpperCase()) {
      case "PASS": return "ready";
      case "WARN": return "warn";
      case "FAIL": return "down";
      default: return "unknown";
    }
  }

  // --- Status strip (DASH-07) ---------------------------------------------
  // The strip is a READ-MODEL over the three polls the panels already run — it adds no
  // endpoint, no fetch and no probe. Every tile degrades to the same typed-Unknown copy
  // its panel uses ("unavailable" / "unknown"), never a fabricated 0 or a false green.

  // setText sets an element's text by id, or does nothing when the id is absent.
  function setText(id, text) {
    var el = document.getElementById(id);
    if (el) { el.textContent = text; }
  }

  // renderStripStack fills the Stack + Model tiles from the /api/status report. It is
  // NOT called from the poll's catch path: a failed status poll keeps the last-good
  // tiles under the global stale dimming (D-11).
  function renderStripStack(report) {
    var dot = document.getElementById("strip-verdict-dot");
    if (dot) { dot.className = "status-dot lg " + overallClass(report && report.overall); }

    var svcs = (report && report.services) || [];
    if (svcs.length === 0) {
      setText("strip-verdict-sub", "No services in the generated stack.");
    } else {
      var notReady = 0;
      svcs.forEach(function (s) { if (s.health !== "ready") { notReady++; } });
      setText("strip-verdict-sub", notReady === 0
        ? svcs.length + " services ready"
        : notReady + " of " + svcs.length + " services not ready");
    }

    // Model identity — omitted (never guessed) when the report carries no model.
    setText("strip-model", (report && report.model) || "unavailable");
    var sub = [];
    if (lastQuant) { sub.push(lastQuant); }
    if (report && report.backend) { sub.push(report.backend); }
    setText("strip-model-sub", sub.join(" \u00b7 "));
  }

  // renderStripMemory fills the Unified memory tile from /api/gpu, honoring the same
  // Known flags renderGPU does: without BOTH a used and an envelope reading the bar is
  // hidden and the tile reads "unavailable" — never a bar drawn from a guessed total.
  function renderStripMemory(g) {
    var bar = document.getElementById("strip-mem-bar");
    var fill = document.getElementById("strip-mem-fill");
    if (g && g.mem_used_known && g.mem_envelope_known && g.mem_envelope_bytes > 0) {
      var pct = Math.max(0, Math.min(100, (g.mem_used_bytes / g.mem_envelope_bytes) * 100));
      setText("strip-mem", fmtGiBNum(g.mem_used_bytes) + " / " + fmtBytes(g.mem_envelope_bytes));
      if (fill) {
        fill.style.width = pct.toFixed(1) + "%";
        fill.className = pct >= 90 ? "mem-bar-fill warn" : "mem-bar-fill";
      }
      if (bar) {
        bar.hidden = false;
        bar.setAttribute("aria-valuenow", pct.toFixed(0));
        bar.setAttribute("aria-valuetext", fmtBytes(g.mem_used_bytes) + " of " + fmtBytes(g.mem_envelope_bytes));
      }
      return;
    }
    if (g && g.mem_used_known) {
      setText("strip-mem", fmtBytes(g.mem_used_bytes));
    } else {
      setText("strip-mem", "unavailable");
    }
    if (bar) { bar.hidden = true; }
  }

  // renderStripGeneration fills the Generation tile from /api/metrics, mirroring
  // renderPerformanceLive's honesty branches exactly: unavailable scrape, unknown
  // activity, idle, and only then a live rate.
  function renderStripGeneration(m) {
    if (!m || !m.available) {
      setText("strip-gen", "unavailable");
      setText("strip-gen-sub", "");
      return;
    }
    if (!m.activity_known) {
      setText("strip-gen", "unknown");
      setText("strip-gen-sub", "slot status unavailable");
      return;
    }
    if (m.idle) {
      setText("strip-gen", "Idle");
      setText("strip-gen-sub", "no active generation");
      return;
    }
    setText("strip-gen", (m.gen_tokens_per_sec || 0).toFixed(1) + " tok/s");
    setText("strip-gen-sub", "prompt " + (m.prompt_tokens_per_sec || 0).toFixed(1) + " tok/s");
  }

  // --- Rendering ----------------------------------------------------------

  // renderVerdict writes the strip's headline word. It is a WORD, not only a colour,
  // which is what lets PASS take the accent family instead of green.
  function renderVerdict(overall) {
    var cls = overallClass(overall);
    verdictEl.className = "verdict verdict-" + cls;
    verdictEl.textContent = overall ? overall.toUpperCase() : "unavailable";
  }

  // SERVICE_GLOSS maps a villa unit to its katakana micro-label, keyed on the unit
  // stem so villa-llama.service and a villa-llama-<slug>.service resident both read
  // as inference. A unit with no entry simply gets no gloss — the labels are
  // decoration and an unknown unit must not invent one.
  var SERVICE_GLOSS = {
    llama: "推論",       // inference
    openwebui: "チャット", // chat
    qdrant: "記憶",      // memory
    embed: "記憶",
    searxng: "検索",     // search
    websafe: "検索",
    dashboard: "操作"    // control
  };
  function serviceGloss(unit) {
    var stem = String(unit || "").replace(/\.service$/, "").replace(/^villa-/, "");
    if (SERVICE_GLOSS[stem]) { return SERVICE_GLOSS[stem]; }
    return stem.indexOf("llama") === 0 ? SERVICE_GLOSS.llama : "";
  }

  function renderHealth(services) {
    if (!services || services.length === 0) {
      healthRows.textContent = "";
      healthRows.appendChild(mutedP("No services in the generated stack."));
      return;
    }
    // Build rows without innerHTML interpolation of server values (XSS-safe).
    healthRows.textContent = "";
    services.forEach(function (svc) {
      var row = document.createElement("div");
      row.className = "health-row";

      var dot = document.createElement("span");
      dot.className = "status-dot " + healthClass(svc.health);
      row.appendChild(dot);

      var name = document.createElement("span");
      name.className = "health-service";
      name.textContent = svc.service;
      row.appendChild(name);

      var jp = serviceGloss(svc.service);
      if (jp) {
        var gloss = document.createElement("span");
        gloss.className = "jp";
        gloss.setAttribute("aria-hidden", "true");
        gloss.textContent = jp;
        row.appendChild(gloss);
      }

      var badge = document.createElement("span");
      badge.className = "badge badge-" + healthClass(svc.health);
      badge.textContent = healthLabel(svc.health);
      row.appendChild(badge);

      var detail = document.createElement("span");
      detail.className = "health-detail";
      detail.textContent = "active: " + (svc.active || "unknown");
      row.appendChild(detail);

      healthRows.appendChild(row);
    });
  }

  // readinessClass maps the tri-state ROCm-readiness indicator (report.rocm_readiness:
  // "ready"/"not-ready"/"unknown") to the EXISTING badge variant per the UI-SPEC color
  // mapping (no-false-green): ready→ready (green), not-ready→warn (amber, NOT red — red is
  // reserved for genuine failure), unknown/absent/unexpected→unknown (gray, the honest
  // off-hardware / unevaluable state). Mirrors the GPU busy_available gray-badge precedent.
  function readinessClass(state) {
    switch (state) {
      case "ready": return "ready";
      case "not-ready": return "warn";
      default: return "unknown"; // "unknown", absent, or anything unexpected → typed-Unknown
    }
  }

  // readinessLabel is the human badge text for the tri-state readiness indicator (DASH-06,
  // UI-SPEC Copywriting Contract). It states readiness ONLY — never implies ROCm is faster.
  function readinessLabel(state) {
    switch (state) {
      case "ready": return "ROCm ready";
      case "not-ready": return "ROCm not ready";
      default: return "ROCm readiness unknown";
    }
  }

  // renderBackend appends the three Phase-10 Health additions into #health-rows AFTER the
  // service rows renderHealth built (DASH-06, UI-SPEC elements 1 & 3): the active backend
  // row (gray "unavailable" badge when absent — never a fabricated default), the image-tag
  // row (omitted entirely when image is unset), and the tri-state ROCm-readiness badge.
  // All server values (backend, image) are set via textContent — NEVER innerHTML — matching
  // the established XSS-safe DOM idiom (renderHealth / renderGPU). Backend identity is
  // sourced from the /api/status poll (report.backend/report.image), not /api/metrics (D-01).
  function renderBackend(backend, image, readiness, speculation, vision, lastTask) {
    if (!healthBackend) { return; }
    healthBackend.textContent = "";

    // Active backend row (element 1). When backend is present, show the resolved name
    // verbatim; when absent/empty, show a gray "unavailable" badge — never a literal default.
    var backendRow = document.createElement("div");
    backendRow.className = "health-row";
    var backendLabel = document.createElement("span");
    backendLabel.className = "health-service";
    backendLabel.textContent = "backend";
    backendRow.appendChild(backendLabel);
    if (backend) {
      var backendVal = document.createElement("span");
      backendVal.className = "health-detail";
      backendVal.textContent = backend;
      backendRow.appendChild(backendVal);
    } else {
      var backendBadge = document.createElement("span");
      backendBadge.className = "badge badge-unknown";
      backendBadge.textContent = "unavailable";
      backendRow.appendChild(backendBadge);
    }
    healthBackend.appendChild(backendRow);

    // Speculation row: the mode the inference unit was started with, reported
    // beside the backend because the two together describe how it decodes.
    var specRow = document.createElement("div");
    specRow.className = "health-row";
    var specLabel = document.createElement("span");
    specLabel.className = "health-service";
    specLabel.textContent = "speculation";
    specRow.appendChild(specLabel);
    var specVal = document.createElement("span");
    specVal.className = "health-detail";
    specVal.textContent = speculation || "off";
    specRow.appendChild(specVal);
    healthBackend.appendChild(specRow);

    // Vision row: whether an image attached in chat will be looked at.
    var visionRow = document.createElement("div");
    visionRow.className = "health-row";
    var visionLabel = document.createElement("span");
    visionLabel.className = "health-service";
    visionLabel.textContent = "vision";
    visionRow.appendChild(visionLabel);
    var visionVal = document.createElement("span");
    visionVal.className = "health-detail";
    visionVal.textContent = vision ? "yes" : "no";
    visionRow.appendChild(visionVal);
    healthBackend.appendChild(visionRow);

    // Last task row (spec v1.11 §10): OMIT the row entirely when report.last_task
    // is absent (sandbox off, or no task has ever run) — the honest empty state is
    // no row, mirroring the image-row precedent above.
    if (lastTask) {
      var taskRow = document.createElement("div");
      taskRow.className = "health-row";
      var taskLabel = document.createElement("span");
      taskLabel.className = "health-service";
      taskLabel.textContent = "last task";
      taskRow.appendChild(taskLabel);
      var taskVal = document.createElement("span");
      taskVal.className = "health-detail";
      taskVal.textContent = lastTask.id + " " + lastTask.state;
      taskRow.appendChild(taskVal);
      healthBackend.appendChild(taskRow);
    }

    // Active image row (element 1). OMIT the row entirely when the image tag is unset — the
    // honest empty state is no row, not a placeholder. Monospace tabular via .health-detail.
    if (image) {
      var imageRow = document.createElement("div");
      imageRow.className = "health-row health-row-stacked";
      var imageLabel = document.createElement("span");
      imageLabel.className = "health-service";
      imageLabel.textContent = "image";
      var imageVal = document.createElement("span");
      imageVal.className = "health-detail";
      imageVal.textContent = image;
      imageRow.appendChild(imageLabel);
      imageRow.appendChild(imageVal);
      healthBackend.appendChild(imageRow);
    }

    // ROCm-readiness badge (element 3) — mirrors the GPU busy_available honest-Unknown
    // precedent: a tri-state badge reusing the existing badge-ready/warn/unknown classes.
    // unknown/absent → gray badge + a muted caption (the honest off-hardware state).
    var readinessRow = document.createElement("div");
    readinessRow.className = "health-row";
    var readinessLbl = document.createElement("span");
    readinessLbl.className = "health-service";
    readinessLbl.textContent = "ROCm readiness";
    readinessRow.appendChild(readinessLbl);
    var readinessBadge = document.createElement("span");
    readinessBadge.className = "badge badge-" + readinessClass(readiness);
    readinessBadge.textContent = readinessLabel(readiness);
    readinessRow.appendChild(readinessBadge);
    healthBackend.appendChild(readinessRow);
    if (readinessClass(readiness) === "unknown") {
      healthBackend.appendChild(mutedP("ROCm readiness can't be evaluated on this host."));
    }
  }

  // memoryBadgeRow builds a "label  badge" metric row (the renderGPU busy-row
  // precedent: a .metric-row whose value slot is a .badge, no .metric-value). All
  // text is set via textContent — never HTML interpolation (XSS-safe idiom).
  function memoryBadgeRow(label, text, cls) {
    var row = document.createElement("div");
    row.className = "metric-row";
    var l = document.createElement("span");
    l.className = "metric-label";
    l.textContent = label;
    row.appendChild(l);
    var badge = document.createElement("span");
    badge.className = "badge badge-" + cls;
    badge.textContent = text;
    row.appendChild(badge);
    return row;
  }

  // renderMemory fills the Memory panel from report.memory on the SAME /api/status
  // poll (CTRL-02 / D-03: no new fetch, endpoint, or probe). The panel ships hidden
  // in the static shell and is unhidden ONLY when report.memory is present — it
  // re-hides if the field disappears, so a memory-off install renders pixel-identical
  // to v1.2. Honesty mapping (UI-SPEC, binding): typed-Unknown → gray "unavailable"
  // badge, never green/red; incomplete index and embedding skew → amber badge-warn,
  // never red (red stays reserved for genuine failure); count/timestamp rows are
  // OMITTED when not proven, never zero-filled. On a failed poll the existing
  // setConnected stale-dimming keeps last-good content — this function is not called
  // from the catch path, no spinner, no animation. All values render via
  // createElement + textContent (XSS-safe — never HTML interpolation of server values).
  function renderMemory(report) {
    if (!memoryPanel || !memoryBody) { return; }
    var mem = report && report.memory;
    if (!mem) {
      memoryPanel.hidden = true;
      return;
    }
    memoryPanel.hidden = false;
    memoryBody.textContent = "";

    // Active embedding identity (config is the single source of truth) — mono, verbatim.
    memoryBody.appendChild(metricRow("embedding model", mem.embedding_model || ""));
    memoryBody.appendChild(metricRow("dimension", String(mem.embedding_dim)));

    // Count + last-indexed rows render ONLY for the indexed/incomplete states and
    // ONLY when the field is actually present — omitted otherwise, never zero-filled.
    var state = mem.recall_state;
    var showRuns = state === "indexed" || state === "incomplete";
    if (showRuns && typeof mem.indexed_chats === "number") {
      memoryBody.appendChild(metricRow("indexed chats", groupThousands(mem.indexed_chats)));
    }
    if (showRuns && mem.last_index_completed_at) {
      // Verbatim RFC3339 — no fabricated relative time (UI-SPEC value format).
      memoryBody.appendChild(metricRow("last indexed", mem.last_index_completed_at));
    }

    // Recall-index state badge per the UI-SPEC state table.
    if (state === "indexed") {
      memoryBody.appendChild(memoryBadgeRow("recall index", "indexed", "ready"));
    } else if (state === "incomplete") {
      memoryBody.appendChild(memoryBadgeRow("recall index", "incomplete", "warn"));
      memoryBody.appendChild(mutedP("Last index run did not complete — re-run villa recall index."));
    } else if (state === "empty") {
      // Honest empty state: no badge, no fabricated count (mirrors the Models empty state).
      var h = document.createElement("p");
      h.className = "model-empty-heading";
      h.textContent = "No recall index yet";
      memoryBody.appendChild(h);
      memoryBody.appendChild(mutedP("Build it with villa recall index — indexed chats appear here once a run completes."));
    } else {
      // "unknown", absent, or anything unexpected → typed-Unknown gray badge — never
      // green, never red (the readinessClass gray-badge convention).
      memoryBody.appendChild(memoryBadgeRow("recall index", "unavailable", "unknown"));
      memoryBody.appendChild(mutedP("Recall index state unavailable."));
    }

    // Embedding-skew indicator (D-10): rendered ONLY on a confident mismatch — amber,
    // NOT red. A match or an unevaluated comparison omits the row entirely (the honest
    // empty state is no row — never a green "ok" for an unevaluated comparison).
    if (mem.embedding_skew === "mismatch") {
      memoryBody.appendChild(memoryBadgeRow("embedding config", "mismatch", "warn"));
      memoryBody.appendChild(mutedP("Configured embedding model differs from the indexed vectors — re-index with villa recall index --rebuild, or revert config.toml."));
    }
  }

  // renderAgent fills the Agent panel from report.coding on the SAME /api/status poll
  // (SURF-01 / D-05: no new fetch, endpoint, or probe). It mirrors renderMemory
  // exactly: the panel ships hidden in the static shell and is unhidden ONLY when
  // report.coding is present — it re-hides if the field disappears, so an agent-off
  // install renders pixel-identical to v1.3. Honesty mapping (28-UI-SPEC.md, binding):
  // a policy-pin MATCH → green badge-ready; a MISMATCH → amber badge-warn (NEVER red);
  // a typed-Unknown pin (or absent cache timings) → gray "unavailable" badge-unknown.
  // version/model/mode/residency rows are OMITTED when their field is absent — never a
  // placeholder, never a guessed swap/shared. Per-model coder usage is selected from
  // report.usage keyed on report.coding.model (honest empty state — never a fabricated
  // 0). Cache effectiveness shows the pct + raw ratio ONLY when proven, else the gray
  // Unknown badge — NEVER a fabricated 0%. NOT called from the catch path. All values
  // render via createElement + textContent (XSS-safe — never HTML interpolation).
  function renderAgent(report) {
    if (!agentPanel || !agentBody) { return; }
    var ag = report && report.coding;
    if (!ag) {
      agentPanel.hidden = true;
      return;
    }
    agentPanel.hidden = false;
    agentBody.textContent = "";

    // Version (mono, verbatim) — omitted when absent.
    if (ag.version) {
      agentBody.appendChild(metricRow("version", ag.version));
    }

    // Policy pin: tri-state badge per the UI-SPEC. match → green, mismatch → amber
    // (NEVER red), anything else (unknown/absent) → gray "unavailable" + caption.
    if (ag.pin_match === "match") {
      agentBody.appendChild(memoryBadgeRow("policy pin", "match", "ready"));
    } else if (ag.pin_match === "mismatch") {
      agentBody.appendChild(memoryBadgeRow("policy pin", "mismatch", "warn"));
      agentBody.appendChild(mutedP("Installed agent binary does not match the policy pin — re-install with villa install --coding-agent, or revert config.toml."));
    } else {
      agentBody.appendChild(memoryBadgeRow("policy pin", "unavailable", "unknown"));
      agentBody.appendChild(mutedP("Agent pin state unavailable."));
    }

    // Model / mode / residency (mono, verbatim) — each OMITTED when absent. Residency
    // is honestly absent (typed-Unknown) when the live envelope is unevaluable; it is
    // NEVER rendered as a guessed swap/shared.
    if (ag.model) {
      agentBody.appendChild(metricRow("model", ag.model));
    }
    if (ag.mode) {
      agentBody.appendChild(metricRow("mode", ag.mode));
    }
    if (ag.residency) {
      agentBody.appendChild(metricRow("residency", ag.residency));
    }

    // Per-model coder usage (USAGE-03 / D-09): select the coder model's cumulative
    // totals out of report.usage.models keyed on report.coding.model. Honest empty
    // state when absent — NOT a fabricated 0.
    var usage = report.usage;
    var entry = null;
    if (usage && usage.models && ag.model && usage.models[ag.model]) {
      entry = usage.models[ag.model];
    }
    if (entry) {
      var prompt = (entry.prompt_tokens && entry.prompt_tokens.cumulative) || 0;
      var generated = (entry.generated_tokens && entry.generated_tokens.cumulative) || 0;
      agentBody.appendChild(metricRow("prompt tokens (total)", groupThousands(prompt)));
      agentBody.appendChild(metricRow("generated tokens (total)", groupThousands(generated)));
    } else {
      agentBody.appendChild(mutedP("No usage recorded yet"));
    }

    // Cache effectiveness (USAGE-04 / D-10): the status core sets cache_effectiveness_pct
    // ONLY when both counts are Known and prompt_n>0; otherwise it is absent. Show the
    // pct + raw ratio when present, else the gray Unknown badge + caption — NEVER a
    // fabricated 0% (28-UI-SPEC.md percentage rule).
    if (typeof ag.cache_effectiveness_pct === "number") {
      agentBody.appendChild(metricRow(
        "cache effectiveness",
        ag.cache_effectiveness_pct.toFixed(1) + "% (" + (ag.cache_n || 0) + "/" + (ag.prompt_n || 0) + ")"));
    } else {
      agentBody.appendChild(memoryBadgeRow("cache effectiveness", "unavailable", "unknown"));
      agentBody.appendChild(mutedP("Cache effectiveness unavailable — llama.cpp timings not yet observed."));
    }
  }

  // renderWebSearch fills the Web Search panel from report.web_search on the SAME
  // /api/status poll (SURF-05 / CTRL-02 / D-03: no new fetch, endpoint, or probe).
  // It mirrors renderMemory/renderAgent exactly: the panel ships hidden in the static
  // shell and is unhidden ONLY when report.web_search is present — it re-hides if the
  // field disappears, so a web-search-off install renders pixel-identical to v1.4.
  //
  // Honesty mapping (34-UI-SPEC.md, binding): the outbound-bounded indicator is the only
  // SECURITY claim in the panel, so it is green ONLY for a real recent verify PASS:
  //   bounded     → green badge-ready "bounded"
  //   not-bounded → amber badge-warn "not bounded" (NEVER red — not a service failure)
  //   else        → gray  badge-unknown "unavailable" + a remediation caption
  // verify_checked_at (RFC3339, verbatim) renders ONLY when present (no fabricated
  // relative time). The frozen status contract (Plan 03, schema 5) ships ONLY
  // {enabled, outbound_bounded, verify_checked_at} — searxng/villa-websafe health are
  // report.services[] rows owned by the Health panel, and the source-gap rows (guard
  // counters, last_query, fetched URLs) have NO host source and are OMITTED here, never
  // fabricated. The empty state (web_search present, no recent verify) is the gray
  // outbound badge + caption. NOT called from the catch path (last-good under stale-dim,
  // setConnected line ~795). All values render via createElement + textContent — never
  // innerHTML — especially the most attacker-influenceable verbatim provenance (T-34-16).
  function renderWebSearch(report) {
    if (!webSearchPanel || !webSearchBody) { return; }
    var ws = report && report.web_search;
    if (!ws) {
      webSearchPanel.hidden = true;
      return;
    }
    webSearchPanel.hidden = false;
    webSearchBody.textContent = "";

    // Outbound bounded: tri-state, derived by the status core from a cached
    // `villa verify search` result with a 24h freshness gate (NEVER from a config bool).
    // Green ONLY for a real recent PASS; amber for a real recent non-PASS; gray for
    // stale/absent/unevaluable — never a false-green security claim (T-34-17).
    var ob = ws.outbound_bounded;
    if (ob === "bounded") {
      webSearchBody.appendChild(memoryBadgeRow("outbound", "bounded", "ready"));
      // Verify freshness (egress-checked timestamp) — verbatim RFC3339, omitted when
      // absent (no fabricated relative time). Only carried for a non-stale result.
      if (ws.verify_checked_at) {
        webSearchBody.appendChild(metricRow("egress checked", ws.verify_checked_at));
      }
    } else if (ob === "not-bounded") {
      webSearchBody.appendChild(memoryBadgeRow("outbound", "not bounded", "warn"));
      if (ws.verify_checked_at) {
        webSearchBody.appendChild(metricRow("egress checked", ws.verify_checked_at));
      }
    } else {
      // "unknown", absent, or anything unexpected → typed-Unknown gray badge + caption.
      // The caption distinguishes a never-run verify from a stale one: a stale result
      // carries verify_checked_at-less "unknown" by the freshness gate, so when no
      // timestamp is present we point at the first run; the UI-SPEC stale variant copy
      // applies whenever a prior check has since aged out.
      webSearchBody.appendChild(memoryBadgeRow("outbound", "unavailable", "unknown"));
      webSearchBody.appendChild(mutedP(
        "Outbound bound not verified — run villa verify search to confirm egress is bounded."));
    }

    // Source-gap rows (guard strip/flag/quarantine counters, last query, fetched URLs)
    // are OMITTED by design: the frozen status contract (Plan 03) carries no host source
    // for them (T-34-18). They render ONLY if the status core ever ships them; until then
    // the renderer never fabricates a 0 / "never" / placeholder.
  }

  // --- Needs attention ----------------------------------------------------
  // GET /api/doctor carries only the non-PASS findings of a doctor run that drove no
  // proof. The panel is hidden until one exists, so an all-PASS run leaves no trace;
  // a failed fetch (null) or an unavailable run keeps whatever was last shown.
  var attentionPanel = document.getElementById("attention-panel");
  var attentionBody = document.getElementById("attention-body");
  var attentionNote = document.getElementById("attention-note");

  // attentionLine builds one labelled line of a finding (remediation, provenance).
  function attentionLine(label, text, cls) {
    var p = document.createElement("p");
    p.className = cls;
    var key = document.createElement("span");
    key.className = "attention-key";
    key.textContent = label;
    p.appendChild(key);
    p.appendChild(document.createTextNode(" " + text));
    return p;
  }

  function renderAttention(view) {
    if (!view || !view.available || !attentionPanel || !attentionBody) { return; }
    var findings = view.findings || [];
    attentionPanel.hidden = findings.length === 0;
    if (findings.length === 0) { return; }
    if (attentionNote) {
      attentionNote.textContent = "villa doctor · proofs not run here · " + (view.checked_at || "");
    }
    attentionBody.textContent = "";
    findings.forEach(function (f) {
      var item = document.createElement("div");
      item.className = "attention-item";

      var head = document.createElement("div");
      head.className = "attention-head";
      head.appendChild(badgeOnly(f.tier, f.tier === "BLOCK" ? "down" : "warn"));
      var id = document.createElement("span");
      id.className = "attention-id";
      id.textContent = f.id;
      head.appendChild(id);
      var name = document.createElement("span");
      name.className = "attention-name";
      name.textContent = f.name;
      head.appendChild(name);
      item.appendChild(head);

      if (f.detail) {
        var detail = document.createElement("p");
        detail.className = "attention-detail";
        detail.textContent = f.detail;
        item.appendChild(detail);
      }
      item.appendChild(attentionLine("Fix", f.remediation, "attention-fix"));
      if (f.provenance) {
        item.appendChild(attentionLine("Source", f.provenance, "attention-prov"));
      }
      attentionBody.appendChild(item);
    });
  }

  // --- Update · Pins ------------------------------------------------------
  // The panel answers two different questions from two different sources: when villa
  // last CHECKED for updates (report.updates, on the /api/status poll) and what this
  // host runs versus what was vetted (GET /api/pins, on the fifth-poll cadence).
  // Nothing here causes a check — that is the whole reason the page can claim zero
  // telemetry without a qualifier.

  // lastCheckAge renders the recorded check's staleness. villa traded automation away
  // for honest staleness, and this is where that trade shows up.
  function lastCheckAge(u) {
    if (typeof u.age_days === "number") {
      if (u.age_days <= 0) { return "today"; }
      return u.age_days === 1 ? "1 day ago" : u.age_days + " days ago";
    }
    return u.checked_at || "unknown";
  }

  // renderUpdates fills the last-check row from report.updates. Never-checked is NOT
  // "0 available": a host that never asked must not read the same as one that asked
  // and found nothing, so the three states get three different badges.
  function renderUpdates(report) {
    if (!pinsLastCheck) { return; }
    var u = report && report.updates;
    pinsLastCheck.textContent = "";

    var key = document.createElement("span");
    key.className = "lastcheck-key";
    key.textContent = "last check";
    pinsLastCheck.appendChild(key);

    var value = document.createElement("span");
    var badgeText = "unavailable";
    var badgeClass = "unknown";
    if (!u || !u.state) {
      value.textContent = "unavailable";
    } else if (u.state === "never_checked") {
      value.textContent = "never";
      badgeText = "never checked";
    } else if (typeof u.available !== "number") {
      // A check that recorded WHEN but not HOW MANY. The badge must not read as
      // "no check": what is unavailable is the count, not the check beside it.
      value.textContent = lastCheckAge(u);
      badgeText = "count unknown";
    } else if (u.available === 0) {
      value.textContent = lastCheckAge(u);
      badgeText = "up to date";
      badgeClass = "ready";
    } else {
      value.textContent = lastCheckAge(u);
      badgeText = u.available + " available";
      badgeClass = "warn";
    }
    pinsLastCheck.appendChild(value);

    var badge = document.createElement("span");
    badge.className = "badge badge-" + badgeClass;
    badge.textContent = badgeText;
    pinsLastCheck.appendChild(badge);
  }

  // pinLabel shortens a digest-pinned image ref to the two parts that identify it:
  // its tag and the head of its digest. The tag alone would not do — open-webui is
  // pinned on the rolling `main` tag, so two different builds carry the SAME tag and
  // a tag-only label would render a real divergence as two identical cells, which is
  // the one thing this column exists to show. The whole ref stays in the title.
  function pinLabel(ref) {
    if (!ref) { return "unavailable"; }
    var at = ref.indexOf("@");
    if (at < 0) { return ref; } // a checksummed asset carries a version, not a digest
    var name = ref.slice(0, at);
    var slash = name.lastIndexOf("/");
    var colon = name.lastIndexOf(":");
    var tag = colon > slash ? name.slice(colon + 1) : name.slice(slash + 1);
    var hex = ref.slice(ref.indexOf(":", at) + 1);
    return tag + "@" + hex.slice(0, 8);
  }

  // pinCell builds one ref cell: the short label to read, the full ref to inspect.
  function pinCell(cls, ref) {
    var cell = document.createElement("span");
    cell.className = cls;
    cell.textContent = pinLabel(ref);
    cell.title = ref || "";
    return cell;
  }

  // pinsHeadCell builds one column header for the vetted-vs-effective table.
  function pinsHeadCell(text) {
    var cell = document.createElement("span");
    cell.textContent = text;
    return cell;
  }

  // renderPins fills the vetted-vs-effective table from /api/pins. null is a FAILED
  // fetch (typed-Unknown), not an empty table: keep the last-good rows under the
  // global stale dimming, the renderModels convention.
  function renderPins(view) {
    if (!view || !pinsBody) { return; }
    if (pinsSerial) {
      pinsSerial.textContent = "manifest serial " + (view.serial || 0);
    }
    pinsBody.textContent = "";
    var rows = view.components || [];
    if (rows.length === 0) {
      pinsBody.appendChild(mutedP("unavailable"));
      return;
    }

    var head = document.createElement("div");
    head.className = "pins-head";
    head.appendChild(pinsHeadCell("Subsystem"));
    head.appendChild(pinsHeadCell("Vetted"));
    head.appendChild(pinsHeadCell("Effective"));
    pinsBody.appendChild(head);

    rows.forEach(function (r) {
      var row = document.createElement("div");
      row.className = "pin-row";

      var component = document.createElement("span");
      component.className = "pin-component";
      component.textContent = r.component;
      var subsystem = document.createElement("span");
      subsystem.className = "pin-subsystem";
      subsystem.textContent = r.subsystem;
      component.appendChild(subsystem);
      row.appendChild(component);

      row.appendChild(pinCell("pin-vetted", r.vetted));
      // Divergence is the point of the column: this host is not running what was
      // vetted, and the colour says so beside the two refs that prove it.
      row.appendChild(pinCell(r.diverged ? "pin-effective diverged" : "pin-effective", r.effective));

      pinsBody.appendChild(row);
    });
  }

  // --- Journal ------------------------------------------------------------

  // HOT_JOURNAL_UNITS are the two units an operator is actually waiting on, so their
  // name carries the accent in the console.
  var HOT_JOURNAL_UNITS = { "villa-inference": true, "villa-task": true };

  // renderJournal fills the console from /api/journal. An unavailable tail renders
  // the page's "unavailable" copy — never an empty console, which would read as a
  // quiet stack rather than as a journal villa could not read.
  var journalUnitSel = document.getElementById("journal-unit");
  var journalPrioSel = document.getElementById("journal-priority");
  var journalTextIn = document.getElementById("journal-text");
  var lastJournal = null;

  // syncJournalUnits rebuilds the unit menu from the lines in hand, keeping the
  // selection even when its unit has scrolled out of the tail.
  function syncJournalUnits(lines) {
    if (!journalUnitSel) { return; }
    var chosen = journalUnitSel.value;
    var units = window.VillaJournalFilter.unitsOf(lines);
    if (chosen && units.indexOf(chosen) < 0) { units.push(chosen); units.sort(); }
    journalUnitSel.textContent = "";
    var all = document.createElement("option");
    all.value = "";
    all.textContent = "All units";
    journalUnitSel.appendChild(all);
    units.forEach(function (u) {
      var o = document.createElement("option");
      o.value = u;
      o.textContent = u;
      journalUnitSel.appendChild(o);
    });
    journalUnitSel.value = chosen;
  }

  function renderJournal(view) {
    if (!view || !journalBody) { return; }
    lastJournal = view;
    journalBody.textContent = "";
    var all = view.lines || [];
    if (!view.available || all.length === 0) {
      journalBody.appendChild(mutedP("unavailable"));
      return;
    }
    syncJournalUnits(all);
    var lines = window.VillaJournalFilter.filterLines(all, {
      unit: journalUnitSel ? journalUnitSel.value : "",
      maxPriority: journalPrioSel ? Number(journalPrioSel.value) : 7,
      text: journalTextIn ? journalTextIn.value : ""
    });
    if (lines.length === 0) {
      journalBody.appendChild(mutedP("no lines match the filters"));
      return;
    }

    lines.forEach(function (l) {
      var row = document.createElement("div");
      row.className = "log-row";

      var at = document.createElement("span");
      at.className = "log-at";
      at.textContent = l.at;
      row.appendChild(at);

      var unit = document.createElement("span");
      unit.className = HOT_JOURNAL_UNITS[l.unit] ? "log-unit hot" : "log-unit";
      unit.textContent = l.unit;
      row.appendChild(unit);

      var msg = document.createElement("span");
      msg.className = "log-msg";
      msg.textContent = l.message;
      row.appendChild(msg);

      journalBody.appendChild(row);
    });

    var cursorRow = document.createElement("div");
    cursorRow.className = "log-row";
    var cursor = document.createElement("span");
    cursor.className = "log-cursor";
    cursor.setAttribute("aria-hidden", "true");
    cursor.textContent = "▮";
    cursorRow.appendChild(cursor);
    journalBody.appendChild(cursorRow);
  }

  [journalUnitSel, journalPrioSel, journalTextIn].forEach(function (el) {
    if (el) {
      el.addEventListener(el === journalTextIn ? "input" : "change", function () {
        renderJournal(lastJournal);
      });
    }
  });

  // --- Footer -------------------------------------------------------------

  // renderFooter fills the footer's two data-driven slots. Neither may fabricate a
  // host fact: the outbound claim is whatever report.web_search says and nothing
  // more, and the right slot names the backend only when the report carries one.
  function renderFooter(report) {
    if (footerOutbound) {
      var ws = report && report.web_search;
      var outbound = "zero";
      if (ws) {
        if (ws.outbound_bounded === "bounded") {
          outbound = "bounded";
        } else if (ws.outbound_bounded === "not-bounded") {
          outbound = "not bounded";
        } else {
          outbound = "unavailable";
        }
      }
      footerOutbound.textContent = "Outbound: " + outbound;
    }
    if (footerHost) {
      var backend = report && report.backend;
      footerHost.textContent = backend ? backend + " · podman rootless" : "podman rootless";
    }
  }

  // --- Workspaces / Tasks (ticket #184) -----------------------------------
  // Read-only panels: Workspaces lists cfg.Workspace via /api/workspaces, Tasks
  // lists the workspace agent's records via /api/tasks. Clicking a task row opens
  // the detail panel, which streams live narration over the SAME SSE endpoint the
  // terminal uses and offers the four guarded writes (approve/approve all/deny/
  // cancel) — never task submission, which stays terminal-only.

  // TERMINAL_TASK_STATES / isTerminalTaskState is the named data shape mirroring
  // taskstore.Terminal (internal/taskstore/state.go) — a table, not scattered
  // string comparisons.
  var TERMINAL_TASK_STATES = { done: true, flagged: true, failed: true, refused: true, cancelled: true, interrupted: true };
  function isTerminalTaskState(state) { return !!TERMINAL_TASK_STATES[state]; }

  // taskStateClass maps a task State to the existing badge vocabulary, mirroring
  // the healthClass/overallClass switch-table pattern.
  function taskStateClass(state) {
    switch (state) {
      case "done": return "ready";
      case "flagged": return "warn";       // a claim to review, never red — flagged is not a hard failure
      case "failed": case "refused": return "down";
      case "running": case "awaiting_approval": return "warn";
      case "queued": return "unknown";
      default: return "unknown";           // cancelled, interrupted, and anything unexpected
    }
  }

  // renderWorkspaces fills the Workspaces panel from /api/workspaces. list is
  // null on a fetch failure — mirrors renderModels: stay on the last-good
  // content (the loading placeholder on persistent failure) rather than
  // fabricating an empty state.
  function renderWorkspaces(list) {
    if (!list) { return; }
    workspacesBody.textContent = "";
    var paths = list.workspaces || [];
    if (paths.length === 0) {
      workspacesBody.appendChild(mutedP("No registered workspaces."));
      return;
    }
    paths.forEach(function (ws) {
      var row = document.createElement("div");
      row.className = "metric-row";
      var v = document.createElement("span");
      v.className = "metric-value";
      v.textContent = ws.path;
      row.appendChild(v);
      workspacesBody.appendChild(row);
    });
  }

  // renderTasks fills the Tasks panel from /api/tasks (ListView). Same
  // null-keeps-last-good convention as renderWorkspaces/renderModels.
  function renderTasks(list) {
    if (!list) { return; }
    tasksBody.textContent = "";
    var tasks = list.tasks || [];
    if (tasks.length === 0) {
      tasksBody.appendChild(mutedP("No tasks yet."));
      return;
    }
    var box = document.createElement("div");
    box.className = "models-list";
    tasks.forEach(function (m) {
      var row = document.createElement("div");
      row.className = "task-row";
      row.setAttribute("role", "button");
      row.setAttribute("tabindex", "0");

      var idCol = document.createElement("div");
      idCol.className = "model-id-col";
      var id = document.createElement("span");
      id.className = "model-id";
      id.textContent = m.id;
      idCol.appendChild(id);
      var ws = document.createElement("span");
      ws.className = "model-quant";
      ws.textContent = m.workspace;
      idCol.appendChild(ws);
      row.appendChild(idCol);

      row.appendChild(badgeOnly(m.state.replace(/_/g, " "), taskStateClass(m.state)));

      var submitted = document.createElement("span");
      submitted.className = "health-detail";
      submitted.textContent = m.submitted_at;
      row.appendChild(submitted);

      if (typeof m.exit === "number") {
        var exit = document.createElement("span");
        exit.className = "health-detail";
        exit.textContent = "exit " + m.exit;
        row.appendChild(exit);
      }

      row.addEventListener("click", function () { openTaskDetail(m.id); });
      row.addEventListener("keydown", function (e) {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          openTaskDetail(m.id);
        }
      });

      box.appendChild(row);
    });
    tasksBody.appendChild(box);
  }

  // badgeOnly builds a bare .badge span (no metric-row wrapper) for a task row's
  // state indicator.
  function badgeOnly(text, cls) {
    var badge = document.createElement("span");
    badge.className = "badge badge-" + cls;
    badge.textContent = text;
    return badge;
  }

  // appendNarrationRow appends one narration/state event to the log, capping the
  // DOM at the last 500 rows.
  function appendNarrationRow(n) {
    var row = document.createElement("div");
    row.className = "narration-row";
    var at = document.createElement("span");
    at.className = "narration-at";
    at.textContent = n.at;
    var text = document.createElement("span");
    text.className = "narration-text";
    text.textContent = n.text || ("state: " + (n.task ? n.task.state : "?"));
    row.appendChild(at);
    row.appendChild(text);
    narrationLog.appendChild(row);
    narrationLog.scrollTop = narrationLog.scrollHeight;
    // ponytail: unbounded narration would grow the DOM forever on a long-running
    // task; cap at the last 500 rows. A virtualized log is the upgrade path if a
    // task ever narrates enough to make 500 rows feel short.
    if (narrationLog.children.length > 500) {
      narrationLog.removeChild(narrationLog.firstChild);
    }
  }

  // openTaskDetail loads the record, unhides the detail panel, and opens the SSE
  // stream for live narration + record updates.
  function openTaskDetail(id) {
    selectedTaskId = id;
    taskDetailPanel.hidden = false;
    narrationLog.textContent = "";
    taskDetailBody.textContent = "";
    taskDetailActions.textContent = "";
    taskDetailBody.appendChild(mutedP("Loading…"));

    fetch("/api/tasks/" + encodeURIComponent(id), { headers: { Accept: "application/json" } })
      .then(function (resp) {
        if (!resp.ok) { throw new Error("task " + resp.status); }
        return resp.json();
      })
      .then(function (task) { renderTaskDetail(task); })
      .catch(function () {
        taskDetailBody.textContent = "";
        taskDetailBody.appendChild(mutedP("Task unavailable."));
      });

    if (taskEventSource) { taskEventSource.close(); }
    taskEventSource = new EventSource("/api/tasks/" + encodeURIComponent(id) + "/events");
    var onEvent = function (e) {
      var n;
      try {
        n = JSON.parse(e.data);
      } catch (err) {
        return;
      }
      appendNarrationRow(n);
      if (n.task) { renderTaskDetail(n.task); }
    };
    taskEventSource.addEventListener("narration", onEvent);
    taskEventSource.addEventListener("state", onEvent);
    // EventSource auto-reconnects on its own (the browser's job) — no custom
    // backoff, and an error never closes the panel.
    taskEventSource.onerror = function () {};
  }

  // closeTaskDetail hides the detail panel and tears down the SSE subscription.
  function closeTaskDetail() {
    taskDetailPanel.hidden = true;
    if (taskEventSource) {
      taskEventSource.close();
      taskEventSource = null;
    }
    selectedTaskId = null;
  }

  // postTaskAction fires one guarded write and resolves {ok, task}.
  function postTaskAction(id, suffix, body) {
    return fetch("/api/tasks/" + encodeURIComponent(id) + suffix, {
      method: "POST",
      headers: { "Content-Type": "application/json", "Accept": "application/json" },
      body: body === undefined ? "{}" : JSON.stringify(body)
    }).then(function (resp) {
      return resp.json().then(function (t) { return { ok: resp.ok, task: t }; });
    });
  }

  // renderTaskActions rebuilds the Approve/Approve all/Deny/Cancel buttons for
  // the current task state.
  function renderTaskActions(task) {
    taskDetailActions.textContent = "";

    function addButton(label, cls, onClick) {
      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = "btn " + cls;
      btn.textContent = label;
      btn.addEventListener("click", onClick);
      taskDetailActions.appendChild(btn);
    }

    if (task.state === "awaiting_approval") {
      addButton("Approve", "btn-primary", function () {
        postTaskAction(task.id, "/approve", { all: false }).then(function (result) {
          if (result.task && result.task.id) { renderTaskDetail(result.task); }
        }).catch(function () {});
      });
      addButton("Approve all", "btn-primary", function () {
        postTaskAction(task.id, "/approve", { all: true }).then(function (result) {
          if (result.task && result.task.id) { renderTaskDetail(result.task); }
        }).catch(function () {});
      });
      addButton("Deny", "btn-secondary", function () {
        postTaskAction(task.id, "/deny").then(function (result) {
          if (result.task && result.task.id) { renderTaskDetail(result.task); }
        }).catch(function () {});
      });
    }
    if (!isTerminalTaskState(task.state)) {
      addButton("Cancel", "btn-secondary", function () {
        postTaskAction(task.id, "/cancel").then(function (result) {
          if (result.task && result.task.id) { renderTaskDetail(result.task); }
        }).catch(function () {});
      });
    }
  }

  // renderTaskDetail rebuilds the detail record view (XSS-safe: metricRow/
  // mutedP/memoryBadgeRow only, every value via textContent).
  function renderTaskDetail(task) {
    taskDetailBody.textContent = "";
    taskDetailBody.appendChild(metricRow("id", task.id));
    taskDetailBody.appendChild(metricRow("workspace", task.workspace));
    taskDetailBody.appendChild(metricRow("instruction", task.instruction));
    taskDetailBody.appendChild(metricRow("mode", task.mode));
    taskDetailBody.appendChild(memoryBadgeRow("state", task.state.replace(/_/g, " "), taskStateClass(task.state)));
    taskDetailBody.appendChild(metricRow("submitted", task.submitted_at));
    if (task.started_at) { taskDetailBody.appendChild(metricRow("started", task.started_at)); }
    if (task.finished_at) { taskDetailBody.appendChild(metricRow("finished", task.finished_at)); }
    if (typeof task.exit === "number") { taskDetailBody.appendChild(metricRow("exit", String(task.exit))); }
    if (task.harness && task.harness.name) {
      taskDetailBody.appendChild(metricRow("harness", task.harness.name + " " + task.harness.version));
    }

    if (task.files && task.files.length > 0) {
      taskDetailBody.appendChild(eyebrowP("Files"));
      task.files.forEach(function (f) {
        taskDetailBody.appendChild(metricRow(f.path, f.action));
      });
    }

    if (task.approvals && task.approvals.length > 0) {
      taskDetailBody.appendChild(eyebrowP("Approvals"));
      task.approvals.forEach(function (a) {
        taskDetailBody.appendChild(metricRow(
          "#" + a.seq + " " + a.tool + " " + a.action + " " + a.path,
          a.answer || "pending"));
      });
    }

    if (task.grounding && task.grounding.checked) {
      taskDetailBody.appendChild(eyebrowP("Grounding"));
      (task.grounding.documents || []).forEach(function (doc) {
        taskDetailBody.appendChild(metricRow(doc.path, doc.claims + " claims"));
        if (doc.unsupported && doc.unsupported.length > 0) {
          taskDetailBody.appendChild(memoryBadgeRow(doc.path, "unsupported claims", "warn"));
          doc.unsupported.forEach(function (u) {
            taskDetailBody.appendChild(metricRow(u.claim, u.reason));
          });
        }
      });
    }

    renderTaskActions(task);
  }

  // renderPerformance fills the Performance panel from /api/metrics (DASH-02). It
  // honors the two honesty flags: when the scrape is unavailable it shows
  // "unavailable" (never zeros, D-11); when available-but-idle it shows
  // "Idle — no active generation." (the gauges are stale snapshots, Pitfall 3 / D-10).
  // Only when generating does it present the tok/s as a live rate.
  function renderPerformance(m) {
    perfBody.textContent = "";
    if (!m || !m.available) {
      renderStripGeneration(m);
      perfBody.appendChild(mutedP("Unavailable"));
      ensureCumulativeBox();
      return;
    }
    renderStripGeneration(m);
    renderPerformanceLive(m);
    // Re-attach the cumulative-usage block (owned by the /api/status poll) AFTER the live
    // rows so it survives this /api/metrics re-render and stays in the same panel (D-10).
    ensureCumulativeBox();
  }

  // renderPerformanceLive renders ONLY the live tok/s rows (the original renderPerformance
  // body). It is split out so renderPerformance can re-attach the cumulative-usage block
  // after it in every branch without duplicating the honesty logic.
  function renderPerformanceLive(m) {
    if (!m || !m.available) {
      perfBody.appendChild(mutedP("Unavailable"));
      return;
    }
    // Activity unknown: /metrics returned but /slots failed AND requests_processing==0, so
    // we cannot tell idle from generating-between-requests. Render Unknown, never a
    // fabricated "Idle" (WR-01 / D-11).
    if (!m.activity_known) {
      perfBody.appendChild(mutedP("Activity unknown — slot status unavailable."));
      return;
    }
    if (m.idle) {
      perfBody.appendChild(mutedP("Idle — no active generation."));
      // Only show resting slot context when the slot count is a real reading.
      if (m.slots_known) {
        perfBody.appendChild(metricRow("active slots", String(m.active_slots || 0)));
      }
      return;
    }
    // Generation tok/s NUMBER comes from /api/metrics; the "(backend)" LABEL comes from the
    // /api/status poll via lastBackend (D-01 — identity lives in status, not metrics). The
    // suffix is appended ONLY here on the generating branch; the idle/activity-unknown/
    // unavailable branches above keep their honest copy and never label a fabricated 0.
    perfBody.appendChild(metricRow("generation",
      (m.gen_tokens_per_sec || 0).toFixed(1) + " tok/s" +
      (lastBackend ? " (" + lastBackend + ")" : "")));
    perfBody.appendChild(metricRow("prompt", (m.prompt_tokens_per_sec || 0).toFixed(1) + " tok/s"));
    if (m.latency_ms != null) {
      perfBody.appendChild(metricRow("prompt-eval latency", m.latency_ms.toFixed(1) + " ms/tok"));
    }
    if (m.slots_known) {
      perfBody.appendChild(metricRow("active slots", String(m.active_slots || 0)));
    }
  }

  // railModels holds the model ids the rail already lists, so the catalog list below it
  // does not show the same model twice.
  var railModels = {};

  // renderRail fills the Models rail from the `models` array of /api/metrics (#460): one
  // row per inference unit, the primary first, each with a state dot, live tok/s while
  // generating, and its footprint. The folding lives in rail.js (VillaRail) so a Node
  // test drives it; this function only builds the DOM. A failed /api/metrics fetch (null)
  // keeps the last-good rows under the stale dimming, like every other panel.
  function renderRail(m) {
    if (!m) { return; }
    var rail = document.getElementById("models-rail");
    var ready = document.getElementById("models-ready");
    var rows = Array.isArray(m.models) ? m.models : [];
    railModels = {};
    rows.forEach(function (r) { railModels[r.model] = true; });
    rail.textContent = "";
    rail.hidden = rows.length === 0;
    var label = window.VillaRail.readyLabel(rows);
    ready.textContent = label;
    ready.hidden = label === "";
    rows.forEach(function (r) {
      var v = window.VillaRail.rowView(r);
      var row = document.createElement("div");
      row.className = "rail-row";
      if (r.primary) { row.classList.add("model-loaded"); }
      row.title = r.unit;

      var dot = document.createElement("span");
      dot.className = "status-dot " + v.dot;
      row.appendChild(dot);

      var idCol = document.createElement("div");
      idCol.className = "model-id-col";
      var name = document.createElement("span");
      name.className = "model-id";
      name.textContent = r.model;
      idCol.appendChild(name);
      var state = document.createElement("span");
      state.className = "model-quant";
      state.textContent = (r.primary ? "primary · " : "") + v.status;
      idCol.appendChild(state);
      row.appendChild(idCol);

      var rate = document.createElement("span");
      rate.className = "rail-rate metric-value";
      rate.textContent = v.rate;
      row.appendChild(rate);

      var draft = document.createElement("span");
      draft.className = "rail-draft metric-value";
      draft.title = "Speculative-draft acceptance since the unit started";
      draft.textContent = v.draft;
      row.appendChild(draft);

      var foot = document.createElement("span");
      foot.className = "rail-footprint metric-value";
      foot.textContent = v.footprint;
      row.appendChild(foot);

      // A resident slot can be removed; the primary is changed by a switch, never here.
      if (!r.primary) {
        var rm = document.createElement("button");
        rm.type = "button";
        rm.className = "btn btn-secondary rail-remove";
        rm.textContent = residentChanging === r.model ? "Removing…" : "Remove";
        rm.disabled = residentChanging !== null;
        rm.setAttribute("aria-label", "Remove " + r.model + " from the resident set");
        rm.addEventListener("click", function () { removeResident(r.model, false); });
        row.appendChild(rm);
      }

      rail.appendChild(row);
    });
  }

  // --- Resident set: add and remove (#466) ---------------------------------

  // residentChanging is the model id an add or remove is in flight for, else null. One
  // change runs at a time: the server serializes them too, and an add may download.
  var residentChanging = null;

  // postResident sends one resident change and resolves to {ok, res}; res is null when
  // the body was not JSON, and the promise never rejects (a network error is res null).
  function postResident(path, body) {
    return fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json", "Accept": "application/json" },
      body: JSON.stringify(body)
    }).then(function (resp) {
      return resp.json().catch(function () { return null; }).then(function (res) {
        return { ok: resp.ok, res: res };
      });
    }).catch(function () { return { ok: false, res: null }; });
  }

  // showResidentStatus writes the outcome line under the rail (an aria-live region).
  function showResidentStatus(text) {
    var el = document.getElementById("resident-status");
    if (!el) { return; }
    el.textContent = text;
    el.hidden = text === "";
  }

  // finishResidentChange ends the in-flight state, reports the outcome and refreshes.
  function finishResidentChange(res) {
    residentChanging = null;
    showResidentStatus(window.VillaRail.changeText(res));
    poll();
  }

  // addResident adds a catalog model to the resident set. The server runs the same
  // admission `villa model resident add` does and refuses what does not fit.
  function addResident(id) {
    residentChanging = id;
    showResidentStatus("Adding " + id + "… a model that is not downloaded is pulled first.");
    poll();
    postResident("/api/models/resident", { model: id }).then(function (r) {
      finishResidentChange(r.res);
    });
  }

  // removeResident removes a slot. A slot mid-request answers busy; the operator is asked
  // before it is stopped anyway, and only then is the request repeated with force.
  function removeResident(id, force) {
    residentChanging = id;
    showResidentStatus("Removing " + id + "…");
    poll();
    postResident("/api/models/resident/" + encodeURIComponent(id) + "/remove", { force: force }).then(function (r) {
      if (r.res && r.res.outcome === "busy") {
        residentChanging = null;
        showResidentStatus("");
        poll();
        if (window.confirm(r.res.reason + "\n\nStop it anyway? The request in flight is cut.")) {
          removeResident(id, true);
        }
        return;
      }
      finishResidentChange(r.res);
    });
  }

  // renderCumulativeUsage fills the stable #cumulative-usage block from report.usage (the
  // /api/status poll, USAGE-02 / D-10) — NOT from /api/metrics, and with NO new fetch or
  // endpoint. It reuses metricRow/mutedP and the exact UI-SPEC copy, inside the existing
  // Performance panel alongside the live tok/s rows. Honesty-by-construction (D-05/D-09):
  //   - status poll unreachable / report null → "Cumulative usage unavailable";
  //   - report present but no usage for the current model → "No usage recorded yet" + body;
  //   - totals present → two grouped integer count rows. NEVER a fabricated 0, never tok/s,
  //     never any prompt/response content (counts only, D-11/D-12).
  function renderCumulativeUsage(report) {
    var box = ensureCumulativeBox();
    if (!box) { return; }
    box.textContent = "";

    // Status poll failed / unreadable → typed-Unknown muted copy (never a fabricated 0).
    if (!report) {
      box.appendChild(mutedP("Cumulative usage unavailable"));
      return;
    }

    // report.usage is the SAME status.Report field villa status exposes (D-10). It is
    // omitted (omitempty) when the store is absent/empty, and carries per-model totals.
    var usage = report.usage;
    var model = report.model || "";
    var entry = null;
    if (usage && usage.models) {
      // Prefer the current configured model's totals; fall back to the sole entry when the
      // report does not surface a model id (counts are still per-model in the store).
      if (model && usage.models[model]) {
        entry = usage.models[model];
      } else {
        var keys = Object.keys(usage.models);
        if (keys.length === 1) { entry = usage.models[keys[0]]; }
      }
    }

    // No usage for the current model yet (field omitted or empty) → honest empty state,
    // NOT a fabricated 0 (D-05/D-09).
    if (!entry) {
      box.appendChild(mutedP("No usage recorded yet"));
      box.appendChild(mutedP(
        "Cumulative token totals appear here once the dashboard has observed generation. " +
        "Totals accumulate while the dashboard service is running."));
      return;
    }

    // Present: two grouped integer count rows (counts only — never tok/s, never a unit
    // beyond the row label). The cumulative values live under .cumulative.
    var prompt = (entry.prompt_tokens && entry.prompt_tokens.cumulative) || 0;
    var generated = (entry.generated_tokens && entry.generated_tokens.cumulative) || 0;
    box.appendChild(metricRow("prompt tokens (total)", groupThousands(prompt)));
    box.appendChild(metricRow("generated tokens (total)", groupThousands(generated)));
  }

  // renderGPU fills the GPU & Memory panel from /api/gpu (DASH-03), MEMORY-FIRST: a
  // used-vs-envelope bar + numeric headline is the lead; the iGPU busy% is a best-effort
  // overlay that shows the gray "Unavailable" badge + the caption when the sysfs reader
  // returns typed-Unknown (D-06) — never a fabricated number.
  function renderGPU(g) {
    renderStripMemory(g);
    gpuBody.textContent = "";
    if (!g) {
      gpuBody.appendChild(mutedP("Unavailable"));
      return;
    }

    // Memory headline (the lead). Each figure carries its own Known flag.
    if (g.mem_used_known && g.mem_envelope_known && g.mem_envelope_bytes > 0) {
      var pct = Math.max(0, Math.min(100, (g.mem_used_bytes / g.mem_envelope_bytes) * 100));
      var bar = document.createElement("div");
      bar.className = "mem-bar";
      // A colour change alone is not a signal: expose the value to AT as well.
      bar.setAttribute("role", "progressbar");
      bar.setAttribute("aria-label", "Unified memory used");
      bar.setAttribute("aria-valuemin", "0");
      bar.setAttribute("aria-valuemax", "100");
      bar.setAttribute("aria-valuenow", pct.toFixed(0));
      var fill = document.createElement("div");
      fill.className = pct >= 90 ? "mem-bar-fill warn" : "mem-bar-fill";
      fill.style.width = pct.toFixed(1) + "%";
      bar.appendChild(fill);
      gpuBody.appendChild(bar);
      gpuBody.appendChild(metricRow("unified memory",
        fmtBytes(g.mem_used_bytes) + " / " + fmtBytes(g.mem_envelope_bytes)));
    } else if (g.mem_used_known) {
      gpuBody.appendChild(metricRow("unified memory used", fmtBytes(g.mem_used_bytes)));
      gpuBody.appendChild(metricRow("envelope", "unavailable"));
    } else {
      gpuBody.appendChild(mutedP("Unified-memory usage unavailable"));
    }

    // Busy% overlay — best-effort (D-06). Known → value; Unknown → gray badge + caption.
    var busyRow = document.createElement("div");
    busyRow.className = "metric-row";
    var busyLabel = document.createElement("span");
    busyLabel.className = "metric-label";
    busyLabel.textContent = "GPU utilization";
    busyRow.appendChild(busyLabel);
    if (g.busy_available) {
      var busyVal = document.createElement("span");
      busyVal.className = "metric-value";
      busyVal.textContent = g.busy_percent + "%";
      busyRow.appendChild(busyVal);
      gpuBody.appendChild(busyRow);
    } else {
      var badge = document.createElement("span");
      badge.className = "badge badge-unknown";
      badge.textContent = "Unavailable";
      busyRow.appendChild(badge);
      gpuBody.appendChild(busyRow);
      gpuBody.appendChild(mutedP(g.busy_reason || "GPU utilization isn't reliably reported on this hardware."));
    }

    // amdgpu hwmon sensors: each row appears only when its own reading is available.
    if (g.temp_available) {
      gpuBody.appendChild(metricRow("temperature", g.temp_c.toFixed(1) + " °C"));
    }
    if (g.power_available) {
      gpuBody.appendChild(metricRow("power", g.power_w.toFixed(1) + " W"));
    }
    if (g.clock_available) {
      gpuBody.appendChild(metricRow("clock", g.clock_mhz + " MHz"));
    }
  }

  // renderModels fills the Models panel from /api/models (DASH-04). Each row shows the
  // model id + quant + a badge (loaded / on disk / catalog-only) and a Switch button.
  // Fit-failing rows (fits=false) render the button DISABLED reading "Won't fit" with the
  // fit detail as an inline note (D-08 — never fire a swap the core would reject). The
  // loaded row carries the accent left-border. An empty list shows the empty-state copy.
  // All server values are rendered via textContent (XSS-safe, no innerHTML interpolation).
  function renderModels(models) {
    // A null/undefined is a FAILED /api/models fetch (typed-Unknown — WR-05),
    // NOT an empty catalog: keep the last-good rows (the stale-dimming
    // convention) instead of fabricating the confident "No models in catalog"
    // empty state. The empty state is reserved for a GENUINE [] from the server.
    if (!models) { return; }
    modelsBody.textContent = "";
    if (models.length === 0) {
      renderModelsEmpty();
      return;
    }

    var count = document.getElementById("models-count");
    if (count) {
      count.textContent = models.length + " in catalog";
      count.hidden = false;
    }
    // The loaded row is the only place the active model's quant is exposed; stash it
    // for the strip's model tile (the frozen /api/status contract carries no quant).
    lastQuant = null;
    models.forEach(function (m) { if (m.loaded && m.quant) { lastQuant = m.quant; } });

    var list = document.createElement("div");
    list.className = "models-list";

    models.forEach(function (m) {
      // The rail above already lists every running unit, with its state.
      if (railModels[m.id]) { return; }
      var row = document.createElement("div");
      row.className = "model-row";
      if (m.loaded) { row.classList.add("model-loaded"); }

      // id + quant
      var idCol = document.createElement("div");
      idCol.className = "model-id-col";
      var name = document.createElement("span");
      name.className = "model-id";
      name.textContent = m.id;
      idCol.appendChild(name);
      if (m.quant) {
        var quant = document.createElement("span");
        quant.className = "model-quant";
        quant.textContent = m.quant;
        idCol.appendChild(quant);
      }
      row.appendChild(idCol);

      // state badge: loaded / on disk / (catalog-only → no badge)
      if (m.loaded) {
        row.appendChild(modelBadge("loaded", "model-badge-loaded"));
      } else if (m.on_disk) {
        row.appendChild(modelBadge("on disk", "model-badge-ondisk"));
      } else {
        // catalog-only: a NAMED state, not an empty spacer — an absent badge is
        // invisible to a screen reader and indistinguishable from a render bug.
        row.appendChild(modelBadge("catalog", "model-badge-ondisk"));
      }

      // The loaded row gets its badge and no button. A disabled "Loaded" control
      // affords nothing the badge beside it has not already said, and two identical
      // words in one row read as a rendering fault.
      if (m.loaded) {
        list.appendChild(row);
        return;
      }

      // Switch action (the single sanctioned write). Disabled for a non-fitting
      // target ("Won't fit", D-08) and while a switch is in flight.
      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = "btn btn-primary model-switch";
      if (!m.fits) {
        btn.textContent = "Won't fit";
        btn.disabled = true;
        btn.title = m.fit_detail || "Does not fit the usable memory envelope.";
        btn.classList.remove("btn-primary");
        btn.classList.add("btn-disabled");
      } else if (switching === m.id) {
        btn.textContent = "Switching…";
        btn.disabled = true;
      } else {
        btn.textContent = "Switch";
        btn.disabled = switching !== null; // block parallel switches
        btn.addEventListener("click", function () { openSwitchDialog(m, btn); });
      }
      row.appendChild(btn);

      // Add to the resident set (#466): enabled only where residentset.Admit says it
      // fits, with the room it leaves shown beside the row.
      var av = window.VillaRail.admitView(m);
      var addBtn = document.createElement("button");
      addBtn.type = "button";
      addBtn.className = "btn btn-secondary model-resident-add";
      if (residentChanging === m.id) {
        addBtn.textContent = "Adding…";
        addBtn.disabled = true;
      } else {
        addBtn.textContent = av.button;
        addBtn.disabled = !av.canAdd || residentChanging !== null;
        addBtn.title = av.note;
        addBtn.setAttribute("aria-label", "Add " + m.id + " to the resident set: " + av.note);
        addBtn.addEventListener("click", function () { addResident(m.id); });
      }
      row.appendChild(addBtn);

      // Inline fit notes (the tooltip is mouse-only; show them inline for keyboard/AT
      // users too): the switch's, then the resident add's.
      list.appendChild(row);
      if (!m.fits && !m.loaded && m.fit_detail) {
        var note = document.createElement("p");
        note.className = "model-fit-note muted";
        note.textContent = m.fit_detail;
        list.appendChild(note);
      }
      if (av.note) {
        var admitNote = document.createElement("p");
        admitNote.className = "model-fit-note muted";
        admitNote.textContent = "Resident: " + av.note;
        list.appendChild(admitNote);
      }
    });

    modelsBody.appendChild(list);
  }

  // renderModelsEmpty shows the "No models in catalog" empty state (Copywriting Contract).
  function renderModelsEmpty() {
    var h = document.createElement("p");
    h.className = "model-empty-heading";
    h.textContent = "No models in catalog";
    var b = mutedP("No models are available to switch to. Pull one with `villa model pull <id>`, then it appears here.");
    modelsBody.appendChild(h);
    modelsBody.appendChild(b);
  }

  // modelBadge builds a status badge for a model row.
  function modelBadge(text, cls) {
    var badge = document.createElement("span");
    badge.className = "badge " + cls;
    badge.textContent = text;
    return badge;
  }

  // --- Guarded switch flow (D-07/D-08) ------------------------------------

  // openSwitchDialog populates and shows the confirm dialog for a fitting model. It sets
  // the title "Switch to {id}?", the fit-verdict line, and remembers the row id; the
  // restart-warning copy is static in the markup. showModal() traps focus + Esc-cancels.
  function openSwitchDialog(m, triggerBtn) {
    pendingModel = m.id;
    lastFocus = triggerBtn || null;
    switchTitle.textContent = "Switch to " + m.id + "?";
    switchFit.textContent = m.fit_detail || "Fits the usable memory envelope.";
    if (typeof switchDialog.showModal === "function") {
      switchDialog.showModal();
      switchConfirm.focus();
    } else {
      // Fallback for a browser without <dialog>: confirm() honors the same copy.
      if (window.confirm("Switch to " + m.id + "?\n\n" + switchFit.textContent +
        "\n\nThis restarts inference — chat is briefly unavailable.")) {
        doSwitch(m.id);
      } else {
        pendingModel = null;
      }
    }
  }

  // closeSwitchDialog dismisses the dialog and restores focus (a11y).
  function closeSwitchDialog() {
    if (switchDialog.open) { switchDialog.close(); }
    if (lastFocus && typeof lastFocus.focus === "function") { lastFocus.focus(); }
  }

  // doSwitch fires the SINGLE sanctioned write: a same-origin JSON POST to
  // /api/models/switch. The same-origin guard is satisfied by the browser sending Origin/
  // Sec-Fetch-Site automatically on a same-origin fetch; we only need the JSON content
  // type. On dispatch the row enters "Switching…" and the existing polling drives the
  // downloading→restarting→ready transition (no SSE, D-07).
  function doSwitch(id) {
    switching = id;
    poll(); // immediate re-render so the row flips to "Switching…" at once
    fetch("/api/models/switch", {
      method: "POST",
      headers: { "Content-Type": "application/json", "Accept": "application/json" },
      body: JSON.stringify({ model: id })
    }).then(function (resp) {
      return resp.json().catch(function () { return null; }).then(function (res) {
        return { ok: resp.ok, res: res };
      });
    }).then(function (result) {
      var res = result.res;
      // Keep `switching` set ONLY on a genuine success the poll loop can confirm:
      // an HTTP-2xx switched/no_op result (the row flips to "loaded" once polling sees
      // it, then clearSwitchIfLoaded clears). Any other terminal result — a refusal
      // (409/422/404), a server error (500, res.refused=false/switched=false), or a
      // missing/garbled body — clears `switching` now so the row never wedges on
      // "Switching…" forever (WR-06).
      var success = result.ok && res && (res.switched || res.no_op);
      if (!success) {
        switching = null;
        poll();
      }
    }).catch(function () {
      // Network error mid-switch: clear the busy state so the user can retry; the global
      // banner (status poll) will already reflect an unreachable dashboard if relevant.
      switching = null;
      poll();
    });
  }

  // clearSwitchIfLoaded clears the in-flight switch state once the polled model list shows
  // the target as the loaded model (the loading→ready transition completed, D-07).
  function clearSwitchIfLoaded(models) {
    if (switching === null || !models) { return; }
    for (var i = 0; i < models.length; i++) {
      if (models[i].id === switching && models[i].loaded) {
        switching = null;
        return;
      }
    }
  }

  // --- Connection state ---------------------------------------------------

  function setConnected(connected) {
    if (connected) {
      banner.hidden = true;
      document.body.classList.remove("stale");
    } else {
      banner.hidden = false;
      // Keep last-good values visible but dimmed (stale-while-revalidating, D-11).
      document.body.classList.add("stale");
    }
  }

  // --- Poll ---------------------------------------------------------------

  // getJSON fetches a panel endpoint, returning the parsed JSON or null on any
  // failure. A per-panel failure is INDEPENDENT (D-11): the panel renders its own
  // typed-Unknown copy; only the /api/status poll drives the global banner.
  function getJSON(path) {
    return fetch(path, { headers: { "Accept": "application/json" } })
      .then(function (resp) {
        if (!resp.ok) { throw new Error(path + " " + resp.status); }
        return resp.json();
      })
      .catch(function () { return null; });
  }

  function poll() {
    // Health / status drives the GLOBAL connection banner (D-11).
    fetch("/api/status", { headers: { "Accept": "application/json" } })
      .then(function (resp) {
        if (!resp.ok) { throw new Error("status " + resp.status); }
        return resp.json();
      })
      .then(function (report) {
        setConnected(true);
        renderVerdict(report.overall);
        renderStripStack(report);
        renderHealth(report.services);
        // Stash the active backend for the Performance tok/s label (D-01: identity lives in
        // /api/status, never /api/metrics) and append the backend/image rows + readiness
        // badge into the Health panel after the service rows.
        lastBackend = report.backend || null;
        renderBackend(report.backend, report.image, report.rocm_readiness, report.speculation, report.vision, report.last_task);
        // Cumulative usage rides the SAME /api/status poll (USAGE-02 / D-10) — no new
        // endpoint, no new fetch. Render it into the stable #cumulative-usage block inside
        // the Performance panel from report.usage (typed-Unknown muted copy when absent).
        renderCumulativeUsage(report);
        // Memory panel rides the SAME /api/status poll (CTRL-02 / D-03 — no new fetch,
        // endpoint, or probe): unhidden only when report.memory is present, re-hidden
        // when it disappears. NOT called from the catch path — on a failed poll the
        // panel keeps last-good content under the global stale dimming.
        renderMemory(report);
        // Agent panel rides the SAME /api/status poll (SURF-01 / D-05 — no new fetch,
        // endpoint, or probe): unhidden only when report.coding is present, re-hidden
        // when it disappears. NOT called from the catch path (last-good under stale dim).
        renderAgent(report);
        // Web Search panel rides the SAME /api/status poll (SURF-05 / CTRL-02 / D-03 — no
        // new fetch, endpoint, or probe): unhidden only when report.web_search is present,
        // re-hidden when it disappears. NOT called from the catch path (last-good under
        // stale dim). XSS-safe: every value via textContent, never innerHTML.
        renderWebSearch(report);
        // The Update · Pins last-check row and both footer slots ride the SAME
        // /api/status poll — report.updates is a READ of the last recorded check, and
        // nothing on this page causes one.
        renderUpdates(report);
        renderFooter(report);
      })
      .catch(function () {
        // The dashboard's own API is unreachable → global banner, keep last-good.
        setConnected(false);
        // The status poll failed → the cumulative block degrades to typed-Unknown muted
        // "Cumulative usage unavailable" (never a fabricated 0, D-05/D-09).
        renderCumulativeUsage(null);
      });

    // Performance + GPU degrade INDEPENDENTLY to their own typed-Unknown copy on a
    // per-panel failure; they never touch the global banner (D-11).
    getJSON("/api/metrics").then(function (m) {
      renderPerformance(m);
      renderRail(m);
    });
    getJSON("/api/gpu").then(renderGPU);

    // Workspaces / Tasks (ticket #184) — read-only, same getJSON null-on-failure
    // convention as every other panel poll.
    getJSON("/api/workspaces").then(function (v) { renderWorkspaces(v); });
    getJSON("/api/tasks").then(function (v) { renderTasks(v); });

    // Models drives the loading→ready transition after a switch: clear the in-flight
    // Switching… state once the target shows as loaded, then re-render the rows.
    getJSON("/api/models").then(function (models) {
      if (models === null) {
        // Fetch failed → typed-Unknown (WR-05): keep the last-good rows under
        // the global stale dimming; never render the fabricated empty state.
        return;
      }
      clearSwitchIfLoaded(models);
      renderModels(models);
    });

    // Pins and the journal ride a fifth of the tick: a journal tail costs a
    // journalctl subprocess per request, and the pin table answers a question that
    // changes only when an update lands. Both still run on the FIRST poll, so the
    // two panels are filled by the time the operator has read the strip.
    if (slowTick % SLOW_EVERY === 0) {
      // Doctor is cached server-side for a minute, so most of these are free.
      getJSON("/api/doctor").then(renderAttention);
      getJSON("/api/pins").then(renderPins);
      getJSON("/api/journal").then(renderJournal);
      getJSON("/api/bench").then(renderBench);
    }
    slowTick++;
  }

  // --- Benchmarks ---------------------------------------------------------

  var benchBody = document.getElementById("bench-body");

  function benchCell(text, cls) {
    var td = document.createElement("td");
    if (cls) { td.className = cls; }
    td.textContent = text;
    return td;
  }

  function benchTable(heads, numFrom) {
    var table = document.createElement("table");
    table.className = "bench-table";
    var tr = document.createElement("tr");
    heads.forEach(function (h, i) {
      var th = document.createElement("th");
      th.scope = "col";
      if (i >= numFrom) { th.className = "bench-num"; }
      th.textContent = h;
      tr.appendChild(th);
    });
    var thead = document.createElement("thead");
    thead.appendChild(tr);
    table.appendChild(thead);
    return table;
  }

  function benchRate(n) { return (Math.round(n * 10) / 10).toString(); }

  // renderBench fills the Benchmarks panel from /api/bench: bench reports grouped by
  // model (the kernel column stays visible), then the eval baselines. Absent stores
  // arrive as empty lists and render an empty state. null is a failed fetch: keep the
  // last-good rows under the global stale dimming.
  function renderBench(view) {
    if (!view || !benchBody) { return; }
    benchBody.textContent = "";
    var reports = view.reports || [];
    var evals = view.evals || [];
    if (reports.length === 0 && evals.length === 0) {
      benchBody.appendChild(mutedP("No bench reports or eval baselines recorded yet. Run villa bench or villa eval."));
      return;
    }

    benchBody.appendChild(eyebrowP("Bench reports"));
    if (reports.length === 0) {
      benchBody.appendChild(mutedP("none recorded"));
    } else {
      var table = benchTable(["Captured", "Quant", "Backend", "Speculation", "Kernel", "pp tok/s", "tg tok/s"], 5);
      var body = document.createElement("tbody");
      var groups = {};
      var order = [];
      reports.forEach(function (r) {
        if (!groups[r.model]) { groups[r.model] = []; order.push(r.model); }
        groups[r.model].push(r);
      });
      order.forEach(function (model) {
        var head = document.createElement("tr");
        head.className = "bench-model";
        var th = benchCell(model || "unknown model");
        th.colSpan = 7;
        head.appendChild(th);
        body.appendChild(head);
        groups[model].forEach(function (r) {
          var row = document.createElement("tr");
          row.appendChild(benchCell(r.captured_at));
          row.appendChild(benchCell(r.quant));
          row.appendChild(benchCell(r.backend));
          row.appendChild(benchCell(r.speculation || "off"));
          row.appendChild(benchCell(r.kernel || "unknown", "bench-kernel"));
          row.appendChild(benchCell(benchRate(r.pp) + (r.void ? " (void)" : ""), r.void ? "bench-num bench-void" : "bench-num"));
          row.appendChild(benchCell(benchRate(r.tg), "bench-num"));
          body.appendChild(row);
        });
      });
      table.appendChild(body);
      var scroll = document.createElement("div");
      scroll.className = "bench-scroll";
      scroll.appendChild(table);
      benchBody.appendChild(scroll);
    }

    benchBody.appendChild(eyebrowP("Eval baselines"));
    if (evals.length === 0) {
      benchBody.appendChild(mutedP("none recorded"));
      return;
    }
    var etable = benchTable(["Model", "Quant", "Suite", "Backend", "Verdict", "Passed", "Failed", "Unconducted", "Skipped"], 5);
    var ebody = document.createElement("tbody");
    evals.forEach(function (e) {
      var row = document.createElement("tr");
      row.appendChild(benchCell(e.model));
      row.appendChild(benchCell(e.quant));
      row.appendChild(benchCell("v" + e.suite_version));
      row.appendChild(benchCell(e.backend));
      row.appendChild(benchCell(e.verdict, e.verdict === "pass" ? "bench-pass" : "bench-fail"));
      row.appendChild(benchCell(String(e.passed), "bench-num"));
      row.appendChild(benchCell(String(e.failed), "bench-num"));
      row.appendChild(benchCell(String(e.unconducted), "bench-num"));
      row.appendChild(benchCell(String(e.skipped), "bench-num"));
      ebody.appendChild(row);
    });
    etable.appendChild(ebody);
    var escroll = document.createElement("div");
    escroll.className = "bench-scroll";
    escroll.appendChild(etable);
    benchBody.appendChild(escroll);
  }

  // --- Lifecycle (visibilitychange pause / D-05) --------------------------

  function startPolling() {
    if (pollTimer !== null) { return; }
    poll(); // immediate fetch on (re)start
    pollTimer = setInterval(poll, POLL_MS);
  }

  function stopPolling() {
    if (pollTimer !== null) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
  }

  document.addEventListener("visibilitychange", function () {
    if (document.hidden) {
      stopPolling();
    } else {
      startPolling(); // resume + immediate re-fetch
    }
  });

  // --- Confirm-dialog wiring (the single guarded write) -------------------

  if (switchConfirm) {
    switchConfirm.addEventListener("click", function () {
      var id = pendingModel;
      pendingModel = null;
      closeSwitchDialog();
      if (id) { doSwitch(id); }
    });
  }
  if (switchCancel) {
    switchCancel.addEventListener("click", function () {
      pendingModel = null;
      closeSwitchDialog();
    });
  }
  if (switchDialog) {
    // Esc-cancel (native <dialog> "cancel" event) must NOT fire the switch.
    switchDialog.addEventListener("cancel", function () {
      pendingModel = null;
      if (lastFocus && typeof lastFocus.focus === "function") { lastFocus.focus(); }
    });
  }

  if (taskDetailClose) {
    taskDetailClose.addEventListener("click", closeTaskDetail);
  }

  // The header's host is the page's own address, not a literal: the shell templates
  // the chat port and nothing else, so whatever loopback address the operator reached
  // the dashboard on is what the subline says.
  setText("header-host", window.location.host);

  // Kick off once the DOM is ready.
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", startPolling);
  } else {
    startPolling();
  }
})();
