# Upstream repairs

## Open a pull request

1. Map the affected DLL to its GitHub repository in Player Sync.
2. Inspect the report in maintainer triage. Prepare the source fix in a fork of the mapped upstream repository and test it against the affected mod version.
3. Push the reviewed branch to your fork. Write a Markdown description with the affected versions, the source change, and verification steps. Remove private player details from the description and any attachments.
4. Preview the proposal with the upstream command. Use the same arguments with `-submit` to open the pull request.

```sh
go run ./cmd/upstream propose -repo author/mod -head contributor:repair/startup -base main -title "Fix startup on game 2.210" -body-file reviewed-fix.md
```

This command uses your existing GitHub CLI login. It gives GitHub the exact already-published head and base. The submit step prints the pull request URL to standard output so it can be passed to the patch tool. [GitHub CLI pull request creation](https://cli.github.com/manual/gh_pr_create)

## Publish the temporary repair

Sign the tested repair delta against the original DLL, including the URL printed by the submit step. Keep the signing seed in the maintainer's credential store and expose it to this process as `PLAYER_SYNC_SIGNING_SEED`. The command needs the original and tested repaired copies of the same mod.

```sh
go run ./cmd/patchctl sign -id mod-startup-2210 -mod Example.dll -version 1.2.3 -before original/Example.dll -after tested/Example.dll -notes "Fix startup on game 2.210" -pr https://github.com/author/mod/pull/123 > patch.json
```

Use the maintainer credential at `/triage` on the configured service. Submit the signed patch with the same upstream repository from the mod mapping. API callers send the object `{"patch": <signed patch>, "upstream": "author/mod"}` to `POST /api/patches` with the maintainer bearer credential. Each client checks the patch against its mapped upstream repository and trusted signing key.

## Check upstream and hand back maintenance

An existing pull request for the same fix and upstream repository can be reused. Check the URL and merge status before using it to sign a repair.

```sh
go run ./cmd/upstream status -repo author/mod -pr https://github.com/author/mod/pull/123
```

The command prints JSON with the URL, the state, and the merge time. The central service independently checks GitHub and records the confirmed merge. Clients retire the temporary repair at the next safe opportunity with the game closed. They reverse only an installed DLL that still matches the applied repair byte for byte, preserving any newer author build.

A closed but unmerged pull request leaves the repair active for triage. A merge retires the temporary repair even when the corresponding official mod release is still pending. Install the official release from the author's channel when available. [GitHub CLI pull request status fields](https://cli.github.com/manual/gh_pr_view)
