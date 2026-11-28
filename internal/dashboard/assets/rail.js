// rail.js — the Models rail's row folding, kept pure (no DOM, no globals read) so a
// Node test can drive it over fixture rows. dashboard.js calls it through
// window.VillaRail; Node loads it through module.exports.
//
// A row is one entry of /api/metrics' `models` array. Every measured field has a
// known/available flag beside it, and a false flag means Unknown: the number next to
// it is not a reading and must never be shown as one.
(function (root) {
  "use strict";

  var GIB = 1073741824;

  // fmtFootprint is the row's memory figure, or "Unknown" when the model could not be
  // sized. Zero bytes is never a stand-in for "not known".
  function fmtFootprint(m) {
    if (!m.footprint_known) { return "Unknown"; }
    return (m.footprint_bytes / GIB).toFixed(1) + " GiB";
  }

  // fmtDraft is the row's speculative-draft acceptance, accepted over drafted tokens
  // since the unit started. An unknown rate (speculation off, nothing drafted yet, an
  // unread unit) is "draft Unknown"; a measured 0 is "draft 0.0%".
  function fmtDraft(m) {
    if (!m.draft_acceptance_known) { return "draft Unknown"; }
    return "draft " + (m.draft_acceptance * 100).toFixed(1) + "%";
  }

  // rowView folds one row into what the rail shows:
  //   dot    the state-dot class (ready | warn | down | unknown)
  //   status the state word
  //   rate   the live rate while generating ("measuring" before the first completed
  //          window), "Unknown" when the unit could not be read,
  //          "" otherwise (an idle unit's gauge is a stale window, not a rate)
  //   footprint the memory figure
  //   draft  the draft acceptance, "" for a stopped or still-loading unit (it claims
  //          no figure), otherwise a percentage or "draft Unknown"
  function rowView(m) {
    var v = { dot: "unknown", status: "Unknown", rate: "Unknown", footprint: fmtFootprint(m), draft: fmtDraft(m) };
    if (m.state === "inactive" || m.state === "failed") {
      v.dot = "down";
      v.status = m.state;
      v.rate = "";
      v.draft = "";
      return v;
    }
    if (!m.ready_known) { return v; }
    if (!m.ready) {
      v.dot = "warn";
      v.status = "loading";
      v.rate = "";
      v.draft = "";
      return v;
    }
    v.dot = "ready";
    if (!m.activity_known) {
      v.status = "activity unknown";
      v.rate = "";
    } else if (m.generating) {
      v.status = "generating";
      // llama.cpp's gauge stays 0 until a request completes: a generating unit at 0
      // has no rate yet, so it reads "measuring", never 0.0 tok/s.
      if (!m.available) { v.rate = "Unknown"; }
      else if (m.gen_tokens_per_sec > 0) { v.rate = m.gen_tokens_per_sec.toFixed(1) + " tok/s"; }
      else { v.rate = "measuring"; }
    } else {
      v.status = "idle";
      v.rate = "";
    }
    return v;
  }

  // readyLabel is the heading's "N / M ready"; a row whose readiness is Unknown is not
  // counted ready. It is empty when there are no rows.
  function readyLabel(models) {
    if (!models || models.length === 0) { return ""; }
    var n = 0;
    models.forEach(function (m) { if (m.ready_known && m.ready) { n++; } });
    return n + " / " + models.length + " ready";
  }

  var api = { rowView: rowView, readyLabel: readyLabel };
  if (typeof module !== "undefined" && module.exports) { module.exports = api; }
  else { root.VillaRail = api; }
})(typeof window !== "undefined" ? window : this);
