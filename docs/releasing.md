# Releasing

Flatpak releases are driven by tags. Pushing a `v*` tag is the only way to publish, so every version in the published repository is also a GitHub Release.

## Steps

1. Bump the version in `internal/overheard/cli.go`:

   ```go
   const version = "0.6.0"
   ```

2. Commit it:

   ```sh
   git commit -am "chore(release): v0.6.0"
   ```

3. Tag and push:

   ```sh
   git tag -a v0.6.0 -m v0.6.0
   git push origin v0.6.0
   ```

The `Flatpak` workflow checks that the tag matches `const version`, builds the
bundle, signs and publishes it to the gh-pages repository, and attaches the
`.flatpak` bundle to a GitHub Release. Users get the update through
`flatpak update`.

## Notes

- The workflow builds from the tagged commit. `flatpak/io.github.metruzanca.Overheard.yml` uses the checkout as its source, so no URL or checksum changes with a release.
- `build-update-repo` runs with `--prune-depth=2`, so only the two most recent builds stay downloadable from the repository. Older GitHub Releases keep their bundles.
- A failed run can be retried with "Re-run jobs" on the same run; it reuses the tag and commit.
- To fix a bad release, ship a new patch tag. Deleting and re-pushing a tag is only safe if the run failed before it published.
