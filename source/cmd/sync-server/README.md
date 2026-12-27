# Player Sync coordination service

## Pre-game preparation

Run the preparation listener separately with its own private spool directory.
Its public routes are `GET /prepare`, `GET /prepare.js`, and the
`/api/preflight/v1/session/<id>` family. Use HTTPS. Forward Authorization on
the API family only and exclude paths, headers and bodies from ingress logs.
The fragment of the preparation link stays on the client. Opening the landing
page only displays a copy action.

The service stores opaque encrypted objects until revocation or expiry after
30 minutes. One object may carry up to 64 MiB of plaintext and 28 bytes of
encryption overhead. A session can declare 256 blobs and 256 MiB of plaintext.
The process reserves up to 512 MiB across all active or retiring session
spools and streams objects directly from disk. Each spool directory belongs to
one listener process. Restarting it clears abandoned ciphertext from that
directory. GET and PUT require fixed Content-Length for bodies when applicable.

The local `GET /api/status` exposes aggregate `preflight` counters for
publication, review, transfer bytes, readiness, limits, expiry and cleanup.
Readiness counts are advisory. Steam and the game verify admission.

## One-time profile transfers

Allow PUT, POST and DELETE on the exact path `/api/pack-exchange` and forward Authorization for those requests only within this feature. Use HTTPS, disable caching and exclude credentials, query strings and bodies from logs. Apply per-client request limits at ingress. PUT stores an encrypted profile in memory for up to ten minutes. POST consumes it once, even if the download disconnects. DELETE cancels an outstanding transfer. A restart clears pending transfers. Check `pack_exchange` and `friend_relay` in `/api/status` before restarting. These transfers are separate from error reports and never enter the triage database.

## Local testing

Run a private instance for local testing.

```bash
go run ./cmd/sync-server -state /path/to/private/state
```

Open `http://127.0.0.1:48121`. Reports remain private in the service state directory. Maintain that directory under the service account with restricted access. Each submission is retained for 14 days by default. Use `-report-ttl 336h` to set the duration. The queue retains up to 80 evidence records and 1,024 submission receipts while storage is available. Intake allows up to 20 submission attempts per minute per direct peer address.

## Public service

Configure the public verification key as a base64 Ed25519 public key in `PLAYER_SYNC_PUBLIC_KEY`. The signing seed stays with the maintainer. Set `PLAYER_SYNC_ADMIN_SHA256` to the 64-character hex digest of a random bearer credential kept in KWallet. The service can also receive the bearer directly in `PLAYER_SYNC_ADMIN_TOKEN` through KWallet. Choose one. An optional `PLAYER_SYNC_GITHUB_TOKEN` increases the GitHub API rate allowance.

```bash
sync-server -public -behind-proxy -listen 10.0.0.7:48121 \
  -admin-listen 127.0.0.1:48122 -state /var/lib/player-sync
```

Point the HTTPS reverse proxy to the private listener and restrict this listener to proxy traffic. Set `-public-host playersync.example.org` if the reverse proxy rewrites the HTTP Host header. Use proxy-level client rate limiting when public visitors share a forwarded peer. Allow streaming responses from `/api/events`. Direct HTTPS mode uses `-tls-cert` and `-tls-key` in place of `-behind-proxy`.

Forward port 48122 over SSH to reach `http://127.0.0.1:48122/triage`. Enter the bearer into the maintainer page for report triage and publication. The public listener has no maintainer routes. The token field stays in page memory. Report attachments are visible only to maintainers and can be deleted from the queue.

Triage groups matching report kinds, mod names and summaries after redaction, case folding and whitespace normalization. Bug reports and repair requests have separate groups. Each group displays a submission count, first and last submission times, a shared triage status, and the distinct logs and screenshots. Identical evidence shares storage while each submission expires on its own schedule. Deleting evidence also removes its associated submissions.

## Mod manager registry

The service mirrors `registry/index.json` from the project's GitHub main branch every two minutes when the verification key is configured. It checks every entry's signature before publishing a new catalogue. An invalid index leaves the last verified state available. Set `-registry-interval` to change the cadence or `-registry=false` to disable the mirror.

Publish add-ons through the signed registry. A release is immutable by ID and version. A verified removal or upstream merge withdraws that version permanently. Publishing a follow-up takes a new version. A merged pull request may precede the author's mod release. The catalogue keeps the original PR link so players can follow the handoff.

Hosting listings support manager updates where available. A GitHub ZIP imported into a manager requires another manual import for future releases.

## Optional crash relay

Two consenting desktops exchange temporary access over Steam. Each reserves a mailbox with an empty POST to `/api/friend-relay`. PUT and GET use separate bearer capabilities and the `Player-Sync-Sequence` header. DELETE with either capability revokes the mailbox. Forward all four methods through HTTPS, retain the Authorization header and disable caching. Never log bodies or credentials.

The server holds opaque encrypted snapshots in memory for up to ten minutes. Restarting it clears those mailboxes. The endpoint stores no Steam identifiers or decryption keys. Aggregate counts are available under `friend_relay` on `/api/status`. The independent triage queue does not ingest these snapshots.

## Interface

| Method and path | Data |
| --- | --- |
| POST /api/reports | JSON with `kind` of `bug` or `repair`, optional `mod`, `summary`, optional `log`, optional `screenshot` as base64 PNG. Returns an opaque submission `id`. |
| GET /api/patches | Current entries with `patch`, `status`, `reason` and optional `upstream` and `merged_at`. |
| GET /api/addons | Signed registry entries and their active or revoked status. |
| GET /api/events | SSE `catalogue` events. Refetch patches on receipt or reconnect. |
| GET /api/status | Counts for intake, clients, writes, publication, revocation and GitHub checks. |
| POST /api/patches | Maintainer bearer. Manual repairs only. JSON with `patch` and optional `upstream` in `OWNER/REPO` form. |
| POST /api/patches/{id}/revoke | Maintainer bearer. JSON with a public `reason`. |
| GET /api/triage | Maintainer bearer. Private evidence records with group counts, first and last submission times and status. |
| PATCH /api/triage/{id} | Maintainer bearer. Set the evidence record's group to `new`, `triaged`, `in-progress` or `resolved`. |
| DELETE /api/triage/{id} | Maintainer bearer. Remove the evidence record, attachments and its submission receipts. |

When sending a deliberate report, clients may include `Idempotency-Key` as 32 lowercase hexadecimal characters generated for that operation. Retrying the same payload with the same key returns the same ID while the submission remains in the queue. A different payload or key is a separate submission. Report intake does not expose group details.

Publication checks the signature and verifies that a linked PR belongs to the configured GitHub upstream. Include the applicable repository and PR for every repair to a GitHub mod. The server polls GitHub every two minutes and withdraws the repair when GitHub reports the PR was merged. The public catalogue links to the PR so players can follow the author's release. The desktop controls restoring local files.
