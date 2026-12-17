# Releasing

m80 is released with [`chant release`](https://intentius.io/chant/cli/release/).
A release is one run of the [release workflow](.github/workflows/publish.yml),
started by hand with a label. The workflow is generated from the `release`
block in [`chant.config.json`](chant.config.json); regenerate it with the
command in its first line rather than editing it.

## Starting a release

```sh
just release          # chant picks the version from the commits since the last release
just release 0.5.0    # or give a bare version
```

Both dispatch `publish.yml` on `main`. To see the label chant would pick, run
`npx @intentius/chant@0.124.128 release next`.

When the run is green, check that the
[GitHub Release](https://github.com/INTENTIUS/m80/releases) has its binaries
and `checksums.txt`, and that the image pulls:

```sh
docker pull ghcr.io/intentius/m80:vX.Y.Z
```

## What the run does

1. **gate** takes the dispatched commit of `main`, whose checks the merge queue
   has already run, and works out the label (`auto` takes it from the commits
   since the previous release).
2. **cut** builds the `m80` binaries for linux and darwin on amd64 and arm64,
   `checksums.txt`, and the `linux/amd64` and `linux/arm64` image from the
   `Dockerfile`. It records the release and pushes the tag `vX.Y.Z`.
3. **publish** pushes the image to `ghcr.io/intentius/m80` as `X.Y.Z`,
   `vX.Y.Z` and `latest`, and publishes the GitHub Release with the binaries
   and checksums. The release notes are generated from the merged pull
   requests.

If the publish job fails after the cut, re-run that job from the run's page
within a day, while the cut's files are kept. It skips whatever an earlier
attempt already published. Never move or delete a tag.

## What a release carries, and what it does not

A release carries the emulator: the binary and the image. KubeMicroVM's release
gate pins an m80 image, so a change to the emulator reaches that gate only
after a release and a bump of their pin.

The harness under `uat/` is different. Their gate clones m80's `main` and runs
`uat/up.sh`, `uat/run.sh` and `uat/Dockerfile` from it, so a change there
reaches them as soon as it merges, with no release. `uat/README.md` lists what
they rely on, and CI checks it against the oldest image they pin.

## Versioning

m80 follows [semantic versioning](https://semver.org). While it is below 1.0,
minor versions carry new behaviour and patch versions carry fixes. Tags are
`vX.Y.Z`.
