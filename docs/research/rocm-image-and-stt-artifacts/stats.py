"""proto-473: per-side median, range and run count from a harness TSV.

usage: python3 -I stats.py <tsv> [skip-rounds]
Rows with a non-200 status are counted as errors and left out of the timing.
"""
import csv
import statistics
import sys

path = sys.argv[1]
skip = int(sys.argv[2]) if len(sys.argv) > 2 else 0
sides: dict[str, list[dict]] = {}
errors: dict[str, int] = {}
with open(path, newline="") as fh:
    for row in csv.DictReader(fh, delimiter="\t"):
        key = row["side"] + ("/" + row["clip"] if "clip" in row else "")
        if row["http"] != "200":
            errors[key] = errors.get(key, 0) + 1
            continue
        if int(row["round"]) <= skip:
            continue
        sides.setdefault(key, []).append(row)

for key, rows in sides.items():
    walls = [float(r["wall_s"]) for r in rows]
    line = (f"{key}: n={len(walls)} median={statistics.median(walls):.2f}s "
            f"range={min(walls):.2f}-{max(walls):.2f}s errors={errors.get(key, 0)}")
    if "gtt_peak" in rows[0]:
        deltas = [int(r["gtt_peak"]) - int(r["gtt_before"]) for r in rows]
        line += f" gtt_peak_over_rest_max={max(deltas) / 2**20:.0f}MiB"
    if "busy_mean" in rows[0]:
        line += f" busy_mean={statistics.median(int(r['busy_mean']) for r in rows):.0f}%"
    if "text" in rows[0]:
        line += f" distinct_transcripts={len({r['text'] for r in rows})}"
    print(line)
