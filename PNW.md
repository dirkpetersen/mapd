# mapd for pnw-pilot

This branch, `pnw-pilot`, is upstream [pfeiferj/mapd](https://github.com/pfeiferj/mapd) at a release tag plus
the few commits below. It is the lasting branch for the mapd of
[pnw-pilot](https://github.com/dirkpetersen/pnw-pilot). Base now: `v2.5.0`.

## What differs from upstream, and why

Three changes. The first, in `cereal/`: mapd stops instead of guessing the msgq layout.

Msgq queues in shared memory do not store their number of reader slots or their size. A program that opens a queue
with other values truncates it and writes at wrong places in queues that the driving code is using. Upstream v2.5.0
finds the values by itself, but uses built-in ones without a message when it cannot, and it does not look in
`openpilot/cereal`, where openpilot 0.11.3 keeps its service definitions.

This build
- reads the number of reader slots from `msgq_repo/msgq/msgq.h` and the queue sizes from `openpilot/cereal`, or from
  `cereal` for older versions, in the openpilot folder (`/data/openpilot`, or `MAPD_OPENPILOT_DIR`);
- compares each queue that it opens and that already exists with these values, before it creates the first one;
- stops with **exit code 78** and the reason if something is unknown or does not fit. It has then changed no queue.

The second, in `extended_state.go`: a road point that is exactly straight no longer removes the target speeds of all
curves after it from `mapdExtendedOut.path`. pnw-pilot reads its curve speeds from there.

The third, in `way.go`: when mapd looks for a new road, the freeway next to an on-ramp no longer wins from up to 1.5 times
the normal distance. Before, the car could be on the ramp for 40 s while mapd gave the limit of the freeway. This keeps
the rest of upstream's commit `75e260a`, which made the same line right for city roads.

Speed limits and the calculation of curve speeds are the ones of upstream. All changes are written so that upstream can
take them. When upstream has them, this branch only needs this file.

## Build and test

`make test`, `make vet` and `make lint` as upstream. The arm64 file comes from the workflow **Release**
(`.github/workflows/release.yml`): start it for this branch in the Actions tab. The file is the artifact `mapd` of the
run. We added one job to it, `check-arm64`, which starts the file on an arm64 machine with a right and a wrong queue
layout (`.github/scripts/check-arm64.sh`).

## New version

1. Fetch the new upstream tag and rebase the commits of this branch on it. Leave out what upstream has taken.
2. Run the tests, then replay recorded drives with the old and the new version and compare limits and curve speeds.
3. Push the branch, start the workflow and have the change reviewed.
4. Tag `<upstream version>-r<reader slots>`, for example `v2.5.0-r25`, and make a release with the artifact as the
   asset `mapd-r25`: the file of the run that was checked, not a new build. The tag starts the workflow once more; do not
   use that file, because its sha256 can be different. The number names the openpilot version that it was tested with; the program itself takes the
   number from `msgq.h`.

## How pnw-pilot pins it

`mapd_release.json` in pnw-pilot has the version, the address of the asset, its size and its sha256.
`openpilot/system/mapd/installer.py` downloads the file, tests the sha256 before every start and starts nothing else.

Release `v2.3.1-r25` and the branch `msgq25-v231` are the version before this branch. They stay as the way back.
