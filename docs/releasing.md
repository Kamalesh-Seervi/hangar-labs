# Releasing hangar

Releases are fully automated by [GoReleaser](https://goreleaser.com) in
`.github/workflows/release.yml` and triggered by pushing a `v*` tag.

## One-time setup

1. **Create the tap repository** `Kamalesh-Seervi/homebrew-tap` (public, with a
   README). GoReleaser writes `Casks/hangar.rb` into it on every release.
2. **Create a fine-grained personal access token** limited to that repository
   with *Contents: Read and write*.
3. **Add it as an Actions secret** named `HOMEBREW_TAP_GITHUB_TOKEN` in
   `Kamalesh-Seervi/hangar-labs` (Settings → Secrets and variables → Actions).

No signing keys are needed: artifacts are signed keyless with cosign using the
workflow's GitHub OIDC identity.

## Cutting a release

```sh
git tag -a v0.1.0 -m "v0.1.0"
git push origin v0.1.0
```

The workflow builds darwin/linux × amd64/arm64 binaries, archives them with
shell completions and man pages, generates SBOMs, signs the checksums, creates
the GitHub release, and updates the cask. Tags with a pre-release suffix
(`v0.2.0-rc.1`) are marked as pre-releases and are **not** pushed to the tap.

Users then install with:

```sh
brew install Kamalesh-Seervi/tap/hangar
```

## Verifying a release

```sh
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp 'https://github.com/Kamalesh-Seervi/hangar-labs/.github/workflows/release.yml@refs/tags/.*' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
sha256sum --ignore-missing -c checksums.txt
```

## Dry run locally

```sh
make snapshot   # goreleaser release --snapshot --clean --skip=sign,sbom,publish
```

GoReleaser needs a git remote to record commit metadata; in a fresh clone of
the GitHub repository this is already the case.
