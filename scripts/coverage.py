#!/usr/bin/env python3
"""Merge a Go cover profile written with -coverpkg across all test binaries and report per package.

A statement counts as covered when any test binary ran it, so a package exercised only through another
package's tests (the API tests drive the incident engine) is credited correctly.

usage: scripts/coverage.py cover.out [--floor TOTAL] [--package-floor PKG=PCT ...] [--all]
"""
import re
import sys
import collections

args = sys.argv[1:]
if not args:
    sys.exit(__doc__)
profile = args.pop(0)
floor = 0.0
pkg_floors = {}
show_all = False
while args:
    a = args.pop(0)
    if a == "--floor":
        floor = float(args.pop(0))
    elif a == "--package-floor":
        k, v = args.pop(0).split("=")
        pkg_floors[k] = float(v)
    elif a == "--all":
        show_all = True
    else:
        sys.exit("unknown argument " + a)

blocks = {}
for line in open(profile).read().splitlines()[1:]:
    m = re.match(r"(.+?):(\d+\.\d+,\d+\.\d+) (\d+) (\d+)", line)
    if not m:
        continue
    key = (m.group(1), m.group(2))
    n, c = int(m.group(3)), int(m.group(4))
    old = blocks.get(key, (n, 0))
    blocks[key] = (n, max(old[1], c))

per = collections.defaultdict(lambda: [0, 0])
for (f, _), (n, c) in blocks.items():
    pk = f.replace("github.com/openduty/openduty/", "").rsplit("/", 1)[0]
    per[pk][0] += n
    per[pk][1] += n if c > 0 else 0

total = sum(v[0] for v in per.values())
hit = sum(v[1] for v in per.values())
pct = 100 * hit / max(1, total)
rows = sorted(per.items(), key=lambda kv: kv[1][1] / max(1, kv[1][0]))
for pk, (n, c) in rows[: len(rows) if show_all else 15]:
    print(f"{100 * c / n:5.1f}%  {n:6d} statements  {pk}")
print(f"\ntotal {pct:.1f}% of {total} statements (floor {floor}%)")

bad = []
if pct < floor:
    bad.append(f"total {pct:.1f}% is below the floor of {floor}%")
for pk, want in pkg_floors.items():
    n, c = per.get(pk, [0, 0])
    got = 100 * c / n if n else 0.0
    if got < want:
        bad.append(f"{pk} {got:.1f}% is below its floor of {want}%")
if bad:
    sys.exit("\n".join(bad))
