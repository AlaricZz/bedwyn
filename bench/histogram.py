"""Write paired 1 ms frequency counts from the successful k6 measurements."""
import csv
import json
import sys
from collections import Counter
from pathlib import Path


def counts(path):
    bins = Counter()
    with path.open() as lines:
        for line in lines:
            point = json.loads(line)
            if point.get("type") == "Point" and point.get("metric") == "ticket_e2e_ms":
                bins[int(point["data"]["value"])] += 1
    if not bins:
        raise ValueError(f"No successful ticket measurements in {path}")
    return bins


run = Path(sys.argv[1])
direct = counts(run / "direct-samples.ndjson")
gateway = counts(run / "gateway-samples.ndjson")
with (run / "histogram.csv").open("w", newline="") as output:
    writer = csv.writer(output, lineterminator="\n")
    writer.writerow(["latency_ms", "direct_count", "gateway_count"])
    for ms in sorted(direct.keys() | gateway.keys()):
        writer.writerow([ms, direct[ms], gateway[ms]])
