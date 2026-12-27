package service

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
)

const supportQueueFixtureProfile = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const supportQueueFixtureOtherProfile = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func supportQueueRequest(method, path, token, target, match, claim string, payload []byte, media string) *http.Request {
	r := httptest.NewRequest(method, path, bytes.NewReader(payload))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if target != "" {
		r.Header.Set(supportPatchProfileHeader, target)
	}
	if match != "" {
		r.Header.Set("If-Match", match)
	}
	if claim != "" {
		r.Header.Set(supportPatchClaimHeader, claim)
	}
	if media != "" {
		r.Header.Set("Content-Type", media)
	}
	return r
}

func supportQueueSnapshot(t *testing.T, manager, pluginID, previousHash string) string {
	t.Helper()
	now := time.Now().UnixMilli()
	raw, err := json.Marshal(map[string]any{
		"schema": 1, "supportAccess": true, "profiles": []any{map[string]any{
			"id": supportQueueFixtureProfile, "manager": manager, "observedAt": now,
			"mods": []any{map[string]any{
				"id": strings.ToLower(pluginID), "version": "1.0.0", "sha256": previousHash,
				"installed": 2, "managerEnabled": 2, "loaded": 0, "active": 0, "enabled": 0,
				"observedAt": now, "reason": "unknown", "reasonSource": "unknown", "settings": []any{},
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSupportPatchQueueAccessAndLimits(t *testing.T) {
	s := vaultFixture(t, vaultFixtureOptions(t))
	owner := packExchangeTestToken(50)
	created := vaultCall(s.PublicHandler(), vaultRequest(http.MethodPut, owner, "*", profileVaultFixture))
	statusCode(t, created, http.StatusCreated)
	ref, tag := created.Header().Get(profileVaultRefHeader), created.Header().Get("ETag")
	adminURL := "/api/triage/profiles/" + ref + "/patches"
	adminGet := func(credential string) *http.Request {
		return supportQueueRequest(http.MethodGet, adminURL, credential, "", "", "", nil, "")
	}
	statusCode(t, vaultCall(s.PublicHandler(), adminGet(testToken)), http.StatusNotFound)
	statusCode(t, vaultCall(s.Handler(), adminGet(owner)), http.StatusUnauthorized)
	statusCode(t, vaultCall(s.Handler(), adminGet(testToken)), http.StatusNoContent)
	get := func(token, profile string) *http.Request {
		return supportQueueRequest(http.MethodGet, supportPatchPath, token, profile, "", "", nil, "")
	}
	statusCode(t, vaultCall(s.PublicHandler(), get(ref, "")), http.StatusNotFound)
	statusCode(t, vaultCall(s.PublicHandler(), get("", "")), http.StatusNotFound)
	statusCode(t, vaultCall(s.PublicHandler(), get(packExchangeTestToken(51), "")), http.StatusNotFound)
	statusCode(t, vaultCall(s.PublicHandler(), get(owner, "non-opaque-profile")), http.StatusBadRequest)
	empty := vaultCall(s.PublicHandler(), get(owner, ""))
	statusCode(t, empty, http.StatusNoContent)
	if empty.Header().Get(profileVaultRefHeader) != ref {
		t.Fatal("empty poll did not confirm authenticated vault scope")
	}
	queue := func(media, condition string) *http.Request {
		return supportQueueRequest(http.MethodPost, adminURL, testToken, supportQueueFixtureProfile, condition, "", []byte("arbitrary bytes"), media)
	}
	statusCode(t, vaultCall(s.Handler(), queue(supportPatchMedia, "")), http.StatusPreconditionFailed)
	statusCode(t, vaultCall(s.Handler(), queue(profileVaultType, tag)), http.StatusUnsupportedMediaType)
	statusCode(t, vaultCall(s.Handler(), queue(supportPatchMedia, tag)), http.StatusUnprocessableEntity)
	oversize := queue(supportPatchMedia, tag)
	oversize.ContentLength = livemodule.MaxFriendPatchBytes + 1
	statusCode(t, vaultCall(s.Handler(), oversize), http.StatusRequestEntityTooLarge)
}

// The fixture writer in internal/desktop creates a signed archive using a
// temporary key. The test linker supplies only its public verification pin.
func TestSupportPatchQueueSignedLifecycle(t *testing.T) {
	file := os.Getenv("PLAYER_SYNC_TEST_FRIEND_PATCH_READ")
	if file == "" {
		t.Skip("set PLAYER_SYNC_TEST_FRIEND_PATCH_READ and link the fixture public pin")
	}
	payload, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	patch, signed, err := livemodule.OpenFriendPatch(payload, time.Now())
	if !signed || err != nil {
		t.Fatalf("could not verify synthetic signed fixture: %v", err)
	}
	for _, state := range []string{"applied", "revoked", "base changed", "expired lease", "expired patch", "deleted profile"} {
		t.Run(state, func(t *testing.T) {
			s := vaultFixture(t, vaultFixtureOptions(t))
			public, maintainer := s.PublicHandler(), s.Handler()
			owner, other := packExchangeTestToken(60), packExchangeTestToken(61)
			snapshot := supportQueueSnapshot(t, "managed", patch.PluginID, patch.PreviousSHA256)
			created := vaultCall(public, vaultRequest(http.MethodPut, owner, "*", snapshot))
			statusCode(t, created, http.StatusCreated)
			statusCode(t, vaultCall(public, vaultRequest(http.MethodPut, other, "*", snapshot)), http.StatusCreated)
			ref, snapshotTag := created.Header().Get(profileVaultRefHeader), created.Header().Get("ETag")
			patchTag := profileVaultTag(payload)
			adminURL := "/api/triage/profiles/" + ref + "/patches"
			enqueue := func(target, latest string) *httptest.ResponseRecorder {
				return vaultCall(maintainer, supportQueueRequest(http.MethodPost, adminURL, testToken, target, latest, "", payload, supportPatchMedia))
			}
			statusCode(t, enqueue(supportQueueFixtureOtherProfile, snapshotTag), http.StatusConflict)
			statusCode(t, enqueue(supportQueueFixtureProfile, profileVaultTag([]byte("stale snapshot"))), http.StatusPreconditionFailed)
			queued := enqueue(supportQueueFixtureProfile, snapshotTag)
			statusCode(t, queued, http.StatusCreated)
			if queued.Header().Get("ETag") != patchTag {
				t.Fatal("enqueue response missing archive identity")
			}
			statusCode(t, enqueue(supportQueueFixtureProfile, snapshotTag), http.StatusOK)
			fetch := func(token, profile string) *httptest.ResponseRecorder {
				return vaultCall(public, supportQueueRequest(http.MethodGet, supportPatchPath, token, profile, "", "", nil, ""))
			}
			statusCode(t, fetch(other, supportQueueFixtureProfile), http.StatusNoContent)
			statusCode(t, fetch(owner, supportQueueFixtureOtherProfile), http.StatusNoContent)
			got := fetch(owner, supportQueueFixtureProfile)
			statusCode(t, got, http.StatusOK)
			if got.Header().Get("ETag") != patchTag || got.Header().Get(supportPatchProfileHeader) != supportQueueFixtureProfile ||
				got.Header().Get(profileVaultRefHeader) != ref || !bytes.Equal(got.Body.Bytes(), payload) {
				t.Fatal("owner did not receive exact archive and profile scope")
			}
			claim := func(account, profile string) *httptest.ResponseRecorder {
				return vaultCall(public, supportQueueRequest(http.MethodPost, supportPatchPath+"/claim", account, profile, patchTag, "", nil, ""))
			}
			cancel := func(match string) *httptest.ResponseRecorder {
				return vaultCall(maintainer, supportQueueRequest(http.MethodDelete, adminURL, testToken, "", match, "", nil, ""))
			}
			statusCode(t, claim(other, supportQueueFixtureProfile), http.StatusConflict)
			statusCode(t, claim(owner, supportQueueFixtureOtherProfile), http.StatusConflict)
			statusCode(t, cancel(snapshotTag), http.StatusPreconditionFailed)
			if state == "deleted profile" {
				statusCode(t, vaultCall(public, vaultRequest(http.MethodDelete, owner, snapshotTag, "")), http.StatusNoContent)
				statusCode(t, fetch(owner, supportQueueFixtureProfile), http.StatusNotFound)
				statusCode(t, claim(owner, supportQueueFixtureProfile), http.StatusNotFound)
				return
			}
			if state == "expired patch" {
				s.supportQueue.mu.Lock()
				s.supportQueue.jobs[ref].ExpiresAt = time.Now().Add(-time.Second)
				s.supportQueue.mu.Unlock()
				statusCode(t, fetch(owner, supportQueueFixtureProfile), http.StatusNoContent)
				statusCode(t, claim(owner, supportQueueFixtureProfile), http.StatusConflict)
				if stats := s.supportQueue.status(time.Now()); stats.Expired != 1 || stats.Bytes != 0 {
					t.Fatalf("the expired patch did not release the archive: %+v", stats)
				}
				return
			}
			if state == "revoked" {
				statusCode(t, cancel(patchTag), http.StatusNoContent)
				statusCode(t, claim(owner, supportQueueFixtureProfile), http.StatusConflict)
				view := vaultCall(maintainer, supportQueueRequest(http.MethodGet, adminURL, testToken, "", "", "", nil, ""))
				statusCode(t, view, http.StatusOK)
				if !strings.Contains(view.Body.String(), `"state":"revoked"`) {
					t.Fatal("maintainer could not see revocation result")
				}
				statusCode(t, fetch(owner, supportQueueFixtureProfile), http.StatusNoContent)
				return
			}
			if state == "base changed" {
				newSnapshot := supportQueueSnapshot(t, "managed", patch.PluginID, strings.Repeat("0", 64))
				statusCode(t, vaultCall(public, vaultRequest(http.MethodPut, owner, snapshotTag, newSnapshot)), http.StatusOK)
				statusCode(t, claim(owner, supportQueueFixtureProfile), http.StatusConflict)
				statusCode(t, fetch(owner, supportQueueFixtureProfile), http.StatusNoContent)
				if stats := s.supportQueue.status(time.Now()); stats.Blocked != 1 || stats.Bytes != 0 {
					t.Fatalf("base mismatch did not close the job: %+v", stats)
				}
				return
			}
			lease := claim(owner, supportQueueFixtureProfile)
			statusCode(t, lease, http.StatusNoContent)
			leaseToken := lease.Header().Get(supportPatchClaimHeader)
			if len(leaseToken) != 43 || lease.Header().Get(profileVaultRefHeader) != ref {
				t.Fatal("claim did not issue an owner-scoped lease")
			}
			statusCode(t, claim(owner, supportQueueFixtureProfile), http.StatusConflict)
			statusCode(t, cancel(patchTag), http.StatusConflict)
			statusCode(t, fetch(owner, supportQueueFixtureProfile), http.StatusNoContent)
			ack := func(account, token, outcome string) *httptest.ResponseRecorder {
				body := []byte(`{"outcome":"` + outcome + `"}`)
				return vaultCall(public, supportQueueRequest(http.MethodPost, supportPatchPath+"/ack", account, "", patchTag, token, body, profileVaultType))
			}
			statusCode(t, ack(other, leaseToken, "applied"), http.StatusConflict)
			statusCode(t, ack(owner, packExchangeTestToken(77), "applied"), http.StatusConflict)
			if state == "expired lease" {
				s.supportQueue.mu.Lock()
				s.supportQueue.jobs[ref].claimUntil = time.Now().Add(-time.Second)
				s.supportQueue.mu.Unlock()
			} else {
				statusCode(t, ack(owner, leaseToken, "retry"), http.StatusNoContent)
				statusCode(t, ack(owner, leaseToken, "retry"), http.StatusNoContent)
			}
			statusCode(t, fetch(owner, supportQueueFixtureProfile), http.StatusOK)
			replacement := claim(owner, supportQueueFixtureProfile)
			statusCode(t, replacement, http.StatusNoContent)
			nextLease := replacement.Header().Get(supportPatchClaimHeader)
			statusCode(t, ack(owner, leaseToken, "applied"), http.StatusConflict)
			statusCode(t, ack(owner, nextLease, "applied"), http.StatusNoContent)
			statusCode(t, ack(owner, nextLease, "applied"), http.StatusNoContent)
			statusCode(t, ack(owner, nextLease, "blocked"), http.StatusConflict)
			statusCode(t, fetch(owner, supportQueueFixtureProfile), http.StatusNoContent)
			stats := s.supportQueue.status(time.Now())
			if stats.Queued != 1 || stats.Applied != 1 || stats.Claimed != 2 || stats.Pending != 0 || stats.Bytes != 0 {
				t.Fatalf("queue counters did not capture each transition once: %+v", stats)
			}
		})
	}
}

func TestSupportPatchQueueRequiresManagedProfileAndCurrentBuild(t *testing.T) {
	s := vaultFixture(t, vaultFixtureOptions(t))
	owner := packExchangeTestToken(80)
	const plugin = "com.example.mod"
	oldHash, newHash := strings.Repeat("1", 64), strings.Repeat("2", 64)
	original := supportQueueSnapshot(t, "vortex", plugin, oldHash)
	created := vaultCall(s.PublicHandler(), vaultRequest(http.MethodPut, owner, "*", original))
	statusCode(t, created, http.StatusCreated)
	ref, tag := created.Header().Get(profileVaultRefHeader), created.Header().Get("ETag")
	now := time.Now()
	job := supportPatchJob{
		supportPatchView: supportPatchView{
			State: "queued", ETag: profileVaultTag([]byte("first archive")), Profile: supportQueueFixtureProfile,
			Plugin: plugin, ExpiresAt: now.Add(time.Hour), UpdatedAt: now,
		},
		payload: []byte("first archive"), previousHash: oldHash,
	}
	// This helper runs after the signature gate. The signed lifecycle above
	// separately exercises the complete path through the HTTP signature gate.
	if _, status := s.enqueueVerifiedSupportPatch(ref, tag, job, now); status != http.StatusConflict {
		t.Fatalf("external manager was accepted as a patch target: HTTP %d", status)
	}
	before := supportQueueSnapshot(t, "managed", plugin, oldHash)
	saved := vaultCall(s.PublicHandler(), vaultRequest(http.MethodPut, owner, tag, before))
	statusCode(t, saved, http.StatusOK)
	tag = saved.Header().Get("ETag")
	if _, status := s.enqueueVerifiedSupportPatch(ref, tag, job, now); status != http.StatusCreated {
		t.Fatalf("verified Managed base was refused: HTTP %d", status)
	}

	// Mark the first claim applied and record the newly installed version.
	q := &s.supportQueue
	q.mu.Lock()
	q.finishLocked(q.jobs[ref], "applied", now)
	q.mu.Unlock()
	after := supportQueueSnapshot(t, "managed", plugin, newHash)
	saved = vaultCall(s.PublicHandler(), vaultRequest(http.MethodPut, owner, tag, after))
	statusCode(t, saved, http.StatusOK)
	tag = saved.Header().Get("ETag")
	if _, status := s.enqueueVerifiedSupportPatch(ref, tag, job, now); status != http.StatusConflict {
		t.Fatalf("stale base was accepted after refresh: HTTP %d", status)
	}
	job.payload = []byte("second archive")
	job.ETag, job.previousHash = profileVaultTag(job.payload), newHash
	if _, status := s.enqueueVerifiedSupportPatch(ref, tag, job, now); status != http.StatusCreated {
		t.Fatalf("refreshed Managed base was refused: HTTP %d", status)
	}
}
