// journalfilter.js — the Journal panel's client-side filter, kept pure (no DOM, no
// globals read) so a Node test can drive it over a fixture view. dashboard.js calls it
// through window.VillaJournalFilter; Node loads it through module.exports.
(function (root) {
  "use strict";

  // filterLines keeps the lines that match every set criterion. f.unit "" matches any
  // unit. f.maxPriority is the least severe level to keep (syslog: 0 emerg .. 7 debug);
  // 7 or unset keeps everything, including a line whose priority journald did not
  // record (-1), which no narrower level can vouch for. f.text is a case-insensitive
  // substring of the message or the unit.
  function filterLines(lines, f) {
    f = f || {};
    var unit = f.unit || "";
    var max = typeof f.maxPriority === "number" ? f.maxPriority : 7;
    var text = (f.text || "").trim().toLowerCase();
    return (lines || []).filter(function (l) {
      if (unit && l.unit !== unit) { return false; }
      if (max < 7 && !(l.priority >= 0 && l.priority <= max)) { return false; }
      if (text && (l.message || "").toLowerCase().indexOf(text) < 0 &&
          (l.unit || "").toLowerCase().indexOf(text) < 0) { return false; }
      return true;
    });
  }

  // unitsOf lists the distinct units present in the lines, sorted.
  function unitsOf(lines) {
    var seen = {};
    (lines || []).forEach(function (l) { seen[l.unit] = true; });
    return Object.keys(seen).sort();
  }

  var api = { filterLines: filterLines, unitsOf: unitsOf };
  if (typeof module !== "undefined" && module.exports) { module.exports = api; }
  else { root.VillaJournalFilter = api; }
})(typeof window !== "undefined" ? window : this);
