# Delta session preparation test service

Use the Linux x64 `player-sync-preflight` artifact from the reviewed GitHub build. Verify the artifact and its checksum before installing. The process listens on `127.0.0.1:18495` and serves the preparation API and invitation page. The unit uses a private disk spool at `/var/cache/player-sync-preflight`.

## Install and verify

The 1.0.0 service and matching proxy snippet add advisory presence. Expose only POST requests on `/api/presence/v1/pulse` and `/api/presence/v1/logout`. Keep `/api/presence/v1/status` on loopback. Preserve the authorization header for lease renewal, disable caching and exclude request data from logs. No Steam Web API key or browser callback is used. The desktop sends reproducible pair tags, so handle them as sensitive metadata.

1. Check the free port and available disk space on Delta. Archive the active HTTPS server configuration with `logbackup save`. Record the backup ID and the original status of the public PlayerSync endpoint.
2. Install the executable at `/usr/local/libexec/player-sync-preflight` and the unit at `/etc/systemd/system/player-sync-preflight.service`. Run `systemd-analyze verify /etc/systemd/system/player-sync-preflight.service`, `systemctl daemon-reload` and `systemctl start player-sync-preflight.service`. Start the unit explicitly for this test.
3. Check the status and listen address over SSH.

   ```sh
   systemctl is-active player-sync-preflight.service
   ss -ltn '( sport = :18495 )'
   curl --fail --silent --show-error http://127.0.0.1:18495/api/status
   ```

4. Install `nginx-preflight.conf` under `/etc/nginx/playersync-preflight.inc`. Add the include directive below inside the existing `playersync.active-iq.com` HTTPS server block. Keep the snippet outside directories loaded by a top-level wildcard. Run `nginx -t` before reloading Nginx.

   ```nginx
   include /etc/nginx/playersync-preflight.inc;
   ```

5. Confirm the landing and script return `200`, an unauthenticated preparation session returns `404`, and the preexisting public status route still reports its original service. Access the new preparation counters from loopback.

   ```sh
   origin=https://playersync.active-iq.com
   curl --fail --silent --show-error --output /dev/null "$origin/prepare"
   curl --fail --silent --show-error --output /dev/null "$origin/prepare.js"
   curl --silent --show-error --output /dev/null --write-out '%{http_code}\n' \
       "$origin/api/preflight/v1/session/0000000000000000000000000000000000000000000000000000000000000000"
   curl --fail --silent --show-error "$origin/api/status"
   ```

6. Run `PLAYER_SYNC_TEST_DELTA=1 go test -count=1 -run ^TestDeltaPreparationLive$ ./internal/preflight` for a synthetic 8 MiB transfer and revocation. For desktop validation, publish a disposable session using authorized test files. Review it from a second desktop, verify a bulk transfer above 48 KiB, record its readiness and revoke the link. Verify that the preparation counters reflect each step and that the session becomes unavailable. Use files near the 64 MiB per-file limit to confirm the end-to-end proxy path if needed for the test workload.

The preparation link holds the guest capability in its fragment. Share it only with the intended recipient. The server supplies aggregate counters for session, byte and rejection activity. The preparation routes suppress Nginx request logging to protect identifiers and credentials.

## Rollback

Restore the original HTTPS server configuration using its recorded VictoriaLogs backup ID, run `nginx -t` and reload Nginx. Verify the preexisting public endpoint. Stop `player-sync-preflight.service` after draining any test sessions and confirm port 18495 is closed. Remove the standalone unit and reload systemd when retiring the test route. The preparation spool is dedicated to disposable ciphertext. Use the service account's spool location for any scoped cleanup.
