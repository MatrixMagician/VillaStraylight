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

  // admitView is what a catalog row's resident control shows, from the row's `admit`
  // (residentset.Admit's answer against the live resident set). A row the server sent
  // without one, or one it could not size, is Unknown and never claimed to fit.
  //   canAdd  whether the Add control is enabled
  //   button  its label
  //   note    the fit line under the row: the room left, or why not (remediation first)
  function admitView(m) {
    var a = (m && m.admit) || { verdict: "unknown" };
    switch (a.verdict) {
      case "fits":
        return {
          canAdd: true, button: "Add",
          note: "Fits beside the resident set, " + (a.left_bytes / GIB).toFixed(1) + " GiB left"
        };
      case "refused":
        return { canAdd: false, button: "Won't fit", note: a.remediation || a.reason || "Does not fit." };
      case "resident":
        return { canAdd: false, button: "Resident", note: "" };
      default:
        return { canAdd: false, button: "Add", note: "Fit unknown" };
    }
  }

  // changeText is the status line after an add or a remove, from the response body (null
  // when the dashboard did not answer). It states the outcome and, for anything that did
  // not go through, the server's own reason.
  function changeText(res) {
    if (!res) { return "The dashboard did not answer; nothing is known to have changed."; }
    var text;
    switch (res.outcome) {
      case "added": text = "Added " + res.model + " on port " + res.port; break;
      case "removed": text = "Removed " + res.model; break;
      case "no_op": text = res.model + " is already resident"; break;
      default: text = res.reason || "The change failed.";
    }
    return res.notes ? text + ". " + res.notes : text;
  }

  var api = { rowView: rowView, readyLabel: readyLabel, admitView: admitView, changeText: changeText };
  if (typeof module !== "undefined" && module.exports) { module.exports = api; }
  else { root.VillaRail = api; }
})(typeof window !== "undefined" ? window : this);
