#!/usr/bin/env bash
# Runs the release file on a real arm64 machine: a healthy start keeps the queues of openpilot and publishes, a wrong
# layout is refused and changes nothing. Usage: check-arm64.sh <mapd>
set -euo pipefail

[ "$(uname -m)" = aarch64 ] || { echo "FAIL: this machine is $(uname -m)"; exit 1; }
mapd=$(realpath "$1")
export OPENPILOT_PREFIX=arm64check USE_MSGQ_PREFIX=true MAPD_MSGQ_QUEUE_SIZE=0
MAPD_OPENPILOT_DIR=$(mktemp -d)
export MAPD_OPENPILOT_DIR
queues=/dev/shm/msgq_$OPENPILOT_PREFIX
segment=524288 # not a built-in size
mkdir -p "$queues" "$MAPD_OPENPILOT_DIR/msgq_repo/msgq" "$MAPD_OPENPILOT_DIR/openpilot/cereal"
cd "$MAPD_OPENPILOT_DIR"

services=(mapdOut mapdExtendedOut mapdIn carState modelV2 selfdriveState gpsLocation gpsLocationExternal)
for name in "${services[@]}"; do
  echo "  { \"$name\", {\"$name\", true, 20.000000, 20, $segment}},"
done > openpilot/cereal/services.h

layout() { echo "#define NUM_READERS $1" > msgq_repo/msgq/msgq.h; }
sums() { (cd "$queues" && sha256sum -- *); }
run() { # sets code
  code=0
  timeout 20 "$mapd" > mapd.log 2>&1 || code=$?
  echo "exit code $code, last lines:"
  tail -n 3 mapd.log
}

for name in "${services[@]}"; do
  truncate -s $((segment + 24 + 24 * 25)) "$queues/$name"
done

echo "== 15 readers in msgq.h, 25 in the queues"
layout 15
before=$(sums)
run
[ "$code" = 78 ] || { echo "FAIL: want exit code 78"; exit 1; }
[ "$before" = "$(sums)" ] || { echo "FAIL: the queues changed"; exit 1; }

echo "== 25 readers in both"
layout 25
run
[ "$code" = 124 ] || { echo "FAIL: mapd did not keep running"; exit 1; }
for name in "${services[@]}"; do
  size=$(stat -c %s "$queues/$name")
  [ "$size" = $((segment + 24 + 24 * 25)) ] || { echo "FAIL: $name has $size bytes"; exit 1; }
done
written=$(od -An -t u8 -j 8 -N 8 "$queues/mapdOut" | tr -d ' ')
[ "$written" -gt 0 ] || { echo "FAIL: mapd published nothing"; exit 1; }
echo "OK: all queues kept their size, mapdOut was written (pointer $written)"
rm -r "$queues"
