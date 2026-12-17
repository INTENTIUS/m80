# Releasing

A release is one run of the [release workflow](.github/workflows/publish.yml), started by hand. [`chant release`](https://intentius.io/chant/cli/release/) generates the workflow from the `release` block in [`chant.config.json`](chant.config.json). Regenerate it with the command in its first line rather than editing it.

## Starting a release

```sh
just release          # chant picks the version from the commits since the last release
just release 0.5.0    # or give a bare version
```

Both dispatch `publish.yml` on `main`. `npx @intentius/chant@0.124.128 release next` shows the label chant would pick.

When the run is green, check the [GitHub Release](https://github.com/INTENTIUS/m80/releases) for binaries and `checksums.txt`, and pull the image:

```sh
docker pull ghcr.io/intentius/m80:vX.Y.Z
```

## What the run does

1. gate takes the dispatched `main` commit, which the merge queue has already checked, and works out the label.
2. cut builds the binaries for linux and darwin on amd64 and arm64, `checksums.txt`, and the `linux/amd64` and `linux/arm64` image. It records the release and pushes the tag `vX.Y.Z`.
3. publish pushes the image to `ghcr.io/intentius/m80` as `X.Y.Z`, `vX.Y.Z` and `latest`, and publishes the GitHub Release with notes generated from the merged pull requests.

If publish fails after the cut, re-run that job from the run's page within a day, while the cut's files are kept. It skips whatever an earlier attempt published. Never move or delete a tag.

## What a release carries

A release carries the binary and the image. KubeMicroVM's release gate pins an m80 image, so an emulator change reaches it only after a release and a bump of their pin. The `uat/` harness reaches them on merge instead, since their gate runs it from `main`. [`uat/README.md`](uat/README.md) lists what they rely on.

## Versioning

[Semantic versioning](https://semver.org), tagged `vX.Y.Z`. Below 1.0, minor versions carry new behaviour and patch versions carry fixes.
