# For agents

Working in the INTENTIUS workspace, `../agents/shared.md` applies too. This file adds what is particular to m80.

## Setup and gate

- The local gate is `just check`: build, vet, gofmt, race tests, docs consistency, the strict docs build (needs `mkdocs-material`), the conformance suite against a freshly built binary, and the UAT interface check (`just uat-interface`). A change merges on it.
- `just test` and `just race` are the quick loops. The race detector is part of the gate; code that touches `internal/vms` or `internal/images` state must pass it.

## Fidelity

- m80 answers like the real Lambda MicroVMs service. A behaviour comes from a recorded fixture under `conformance/` or from the service model. Anything else gets a row in `docs/unrecorded.md`.
- Recording against live AWS is done by a person. Agents do not run anything against a real account.

## The UAT harness is an interface

KubeMicroVM's release gate clones m80's `main` and runs `uat/up.sh`, `uat/run.sh` and `uat/Dockerfile` with an older m80 image. `uat/README.md` lists what they rely on, and `uat/test_interface.sh` checks it. A change under `uat/` reaches them on merge, not on release, so never pass a new flag from `up.sh` unless an environment variable turns it on.

`just uat-up` and `just uat-run` run the harness on a local k3d cluster named `m80-uat`. It costs nothing.

## Merging

main takes changes through the merge queue. Queue with `gh pr merge <n> --auto --squash` and stop.

## Generated workflows

`.github/workflows/publish.yml` is written by `chant release workflow --forge github` from the `release` block in `chant.config.json`. Edit that block and regenerate with the command in the file's first line. The other workflows are edited by hand.

## Releases

`just release` dispatches `publish.yml`, described in `RELEASING.md`. Agents do not start a release unless a person has asked for that one.
