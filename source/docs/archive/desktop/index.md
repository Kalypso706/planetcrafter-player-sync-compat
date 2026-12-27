# Desktop archive

These documents are preserved for maintenance and historical reference. For current installation and play instructions, use the [Player Sync guide](../../../README.md).

- [Full desktop usage and support](usage.md)
- [Version selection and migration notes](README.md)
- [Desktop controls](internal/desktop/README.md)
- [F7 bridge and compatibility notes](deploy/manager/README.md)
- [Desktop architecture](docs/design.md)
- [Packaging and signed updates](docs/packaging.md)

To exercise the archived code path, run `go test -tags=playersync_legacy ./...`. For maintenance builds, use `PLAYER_SYNC_LEGACY=1 bash deploy/build.sh`. The packaging switches for that path are `--legacy-full-auto`, `--electron-candidate`, `--desktop-candidate` and `--legacy-monitor`.
