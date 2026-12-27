package desktop

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
)

const (
	supportPatchPoll      = 15 * time.Second
	supportPatchCycle     = modManagerOperationTimeout
	supportPatchClaimTime = 4 * time.Second
	supportPatchAckRetry  = time.Minute
	supportPatchQueuePath = "/patches"
	supportPatchProfile   = "X-Player-Sync-Profile"
	supportPatchClaim     = "X-Player-Sync-Claim"
)

var (
	errSupportPatchTransport = errors.New("the support patch service could not confirm this operation")
	errSupportPatchChanged   = errors.New("the support patch, sharing permission or selected profile changed")
)

type supportPatchScope struct {
	scope       profileInventoryScope
	generation  uint64
	managedRoot string
	profile     string
	reference   string
}

type supportPatchDelivery struct {
	tag, profile string
	archive      []byte
}

type supportPatchReceipt struct {
	reference, profile, tag, claim, outcome string
	retryUntil                              time.Time
}

// The background worker owns its receipt. The server can retry a bounded
// lease, while the local installer still checks the exact previous DLL hash.
func (a *App) watchSupportPatches(ctx context.Context) {
	ticker := time.NewTicker(supportPatchPoll)
	defer ticker.Stop()
	var receipt *supportPatchReceipt
	for ctx.Err() == nil {
		cycle, cancel := context.WithTimeout(ctx, supportPatchCycle)
		a.pollSupportPatch(cycle, &receipt)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) pollSupportPatch(ctx context.Context, receipt **supportPatchReceipt) {
	a.mu.Lock()
	v := &a.profileVault
	target := supportPatchScope{scope: a.profileInventoryScopeLocked(), generation: v.generation, reference: v.reference}
	if !a.supportPatchScopeCurrentLocked(target) {
		a.mu.Unlock()
		return
	}
	owner := v.owner
	a.mu.Unlock()
	defer clear(owner[:])

	remote, err := newProfileVaultTransport(owner[:])
	if err != nil {
		a.supportPatchTransportFailed()
		return
	}
	defer remote.Close()
	a.checkSupportPatch(ctx, owner[:], target, remote, receipt)
}

func (a *App) supportPatchScopeCurrentLocked(target supportPatchScope) bool {
	v := &a.profileVault
	return a.config.SupportPatches && a.config.ProfileVaultEnabled && !a.config.ProfileVaultDelete &&
		a.config.Server == defaultService && v.hasOwner && v.reference != "" &&
		v.reference == target.reference && v.generation == target.generation &&
		a.profileInventoryScopeLocked() == target.scope && target.scope.root != "" &&
		a.runtimeRoot == "" && !a.gameOpen && a.gameState == "closed" && !a.modManagerBlockedLocked()
}

func (a *App) supportPatchScopeCurrent(target supportPatchScope) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.supportPatchScopeCurrentLocked(target)
}

// The installed copy changes location with each new revision. Match the
// stable Managed profile identity saved by the vault.
func supportPatchProfileID(scope profileInventoryScope, profile nativeProfile, owner []byte) (string, error) {
	keyBytes, err := hkdf.Key(sha256.New, owner, nil, "player-sync/vault/v1/local-profile-id", 32)
	if err != nil {
		return "", err
	}
	defer clear(keyBytes)
	key := [32]byte(keyBytes)
	defer clear(key[:])
	return managedVaultProfileID(key, scope, profile), nil
}

func (a *App) currentSupportPatchProfile(ctx context.Context, scope profileInventoryScope) (nativeProfile, error) {
	record, _, err := a.readModManagerPointer(ctx, scope)
	if err != nil || record.Profile == "" {
		return nativeProfile{}, errSupportPatchChanged
	}
	current, err := a.openModManagerProfile(ctx, record)
	if err != nil {
		return nativeProfile{}, err
	}
	if scope.manager == "vortex" || (scope.manager == "modconfmenu" && setupVortexMarkers(scope.root)) {
		game, active := currentVortexProfileGame(filepath.Dir(scope.root))
		if !active.Fresh || game.HostBusy || active.ActiveID == "" || active.ActiveID != active.DeployedID ||
			game.Instance == "" || current.SourceID != active.ActiveID || current.Instance != game.Instance {
			return nativeProfile{}, errSupportPatchChanged
		}
	}
	policy, err := readSessionSharingPolicy(ctx, current.Root)
	if err != nil || !policy.shareExplicit || !policy.share {
		return nativeProfile{}, errSupportPatchChanged
	}
	return current, nil
}

func (a *App) checkSupportPatch(ctx context.Context, owner []byte, target supportPatchScope, remote *profileVaultTransport,
	receipt **supportPatchReceipt) {
	if remote.Reference() != target.reference || !a.supportPatchScopeCurrent(target) {
		return
	}
	if *receipt != nil {
		pending := *receipt
		if pending.reference == target.reference && time.Now().Before(pending.retryUntil) {
			err := remote.ackSupportPatch(ctx, *pending)
			if err != nil && !errors.Is(err, errSupportPatchChanged) {
				a.supportPatchTransportFailed()
				return
			}
			if err == nil {
				a.supportPatchCount("receipts confirmed")
			}
		} else {
			a.supportPatchCount("receipts elapsed")
		}
		*receipt = nil
	}
	current, err := a.currentSupportPatchProfile(ctx, target.scope)
	if err != nil {
		a.supportPatchCount("profile checks deferred")
		a.noteOnce("Support patch profile unavailable", "info",
			"Automatic support patches require a verified Managed profile with multiplayer sharing enabled.", true)
		return
	}
	target.managedRoot = current.Root
	target.profile, err = supportPatchProfileID(target.scope, current, owner)
	if err != nil || !a.supportPatchScopeCurrent(target) {
		a.supportPatchCount("profile checks superseded")
		return
	}
	a.noteOnce("Support patch profile unavailable", "info", "", false)
	a.supportPatchCount("polls")
	job, err := remote.getSupportPatch(ctx, target.profile)
	if err != nil {
		if errors.Is(err, errSupportPatchChanged) {
			a.supportPatchCount("polls superseded")
			return
		}
		a.supportPatchTransportFailed()
		return
	}
	a.noteOnce("Support patch service unavailable", "warn", "", false)
	if job.archive == nil {
		return
	}
	a.processSupportPatch(ctx, remote, target, owner, job, receipt)
}

func (a *App) processSupportPatch(ctx context.Context, remote *profileVaultTransport, target supportPatchScope, owner []byte,
	job supportPatchDelivery, receipt **supportPatchReceipt) {
	if err := a.recheckSupportPatch(ctx, target, owner); err != nil {
		a.supportPatchCount("superseded")
		return
	}
	var claim string
	authorizeCommit := func(ctx context.Context) error {
		if err := a.recheckSupportPatch(ctx, target, owner); err != nil {
			return err
		}
		// Take the short server lease at the final commit point, after the
		// replacement is validated and the existing Managed copy is staged.
		claimCtx, cancel := context.WithTimeout(ctx, supportPatchClaimTime)
		defer cancel()
		var err error
		claim, err = remote.claimSupportPatch(claimCtx, job)
		if err != nil {
			return err
		}
		// The network request can outlive a local manager or sharing change.
		// Check again while the installer still holds its commit locks.
		if err := a.recheckSupportPatch(ctx, target, owner); err != nil {
			return err
		}
		if err := a.modManagerLaunchIdle(ctx, target.scope); err != nil {
			return errSupportPatchChanged
		}
		return nil
	}
	wait, err := a.applyFriendDropPatchGuarded(ctx, target.scope, job.archive, authorizeCommit)
	if wait {
		a.supportPatchCount("deferred")
		return
	}
	outcome := "applied"
	switch {
	case errors.Is(err, errSupportPatchChanged), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), ctx.Err() != nil:
		outcome = "retry"
		a.supportPatchCount("superseded")
	case errors.Is(err, errSupportPatchTransport):
		a.supportPatchTransportFailed()
		return
	case err != nil:
		outcome = "blocked"
		// Review failures can occur before the commit lease is claimed.
		// Record the terminal refusal only while the same choice is active.
		if claim == "" {
			if a.recheckSupportPatch(ctx, target, owner) != nil {
				return
			}
			claim, err = remote.claimSupportPatch(ctx, job)
			if err != nil {
				a.supportPatchCount("refusals superseded")
				return
			}
		}
		a.flag("Support patches blocked", "warn", "A queued support patch did not match the verified Managed profile or package requirements.")
	default:
		a.flag("Support patches applied", "info", "Installed a verified support patch in the Managed profile for the next launch.")
		a.mu.Lock()
		a.wakeProfileVaultLocked()
		a.mu.Unlock()
	}
	if claim == "" {
		return
	}
	result := supportPatchReceipt{reference: target.reference, profile: job.profile, tag: job.tag,
		claim: claim, outcome: outcome, retryUntil: time.Now().Add(supportPatchAckRetry)}
	// The operation context may have timed out at the final local check.
	// A brief receipt call releases the lease, including after cancellation.
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), supportPatchClaimTime)
	defer cancel()
	if err := remote.ackSupportPatch(ackCtx, result); err != nil && !errors.Is(err, errSupportPatchChanged) {
		*receipt = &result
		a.supportPatchTransportFailed()
	} else if err == nil {
		a.supportPatchCount("receipts confirmed")
	}
}

func (a *App) recheckSupportPatch(ctx context.Context, target supportPatchScope, owner []byte) error {
	if !a.supportPatchScopeCurrent(target) {
		return errSupportPatchChanged
	}
	current, err := a.currentSupportPatchProfile(ctx, target.scope)
	if err != nil || current.Root != target.managedRoot {
		return errSupportPatchChanged
	}
	id, err := supportPatchProfileID(target.scope, current, owner)
	if err != nil || id != target.profile || !a.supportPatchScopeCurrent(target) {
		return errSupportPatchChanged
	}
	return ctx.Err()
}

func (a *App) supportPatchCount(outcome string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.counters["Support patch "+outcome]++
}

func (a *App) supportPatchTransportFailed() {
	a.supportPatchCount("request failures")
	a.noteOnce("Support patch service unavailable", "warn", "Player Sync could not reach the support patch coordinator. Delivery will retry.", true)
}

func (v *profileVaultTransport) getSupportPatch(ctx context.Context, profile string) (supportPatchDelivery, error) {
	resp, err := v.requestSupportPatch(ctx, http.MethodGet, "", profile, "", "", nil)
	if err != nil {
		return supportPatchDelivery{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return supportPatchDelivery{}, nil
	}
	tag := resp.Header.Get("ETag")
	if resp.StatusCode != http.StatusOK ||
		!profileVaultHeaderMatches(resp.Header, supportPatchProfile, profile) ||
		!profileVaultHeaderMatches(resp.Header, "Content-Type", "application/octet-stream") ||
		resp.Header.Get("Content-Encoding") != "" || !validProfileVaultETag(tag) ||
		resp.ContentLength > livemodule.MaxFriendPatchBytes {
		return supportPatchDelivery{}, errSupportPatchTransport
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, livemodule.MaxFriendPatchBytes+1))
	if err != nil || len(data) == 0 || len(data) > livemodule.MaxFriendPatchBytes ||
		!profileVaultHeaderMatches(resp.Header, "ETag", profileVaultETag(data)) {
		return supportPatchDelivery{}, errSupportPatchTransport
	}
	return supportPatchDelivery{tag: tag, profile: profile, archive: data}, nil
}

func (v *profileVaultTransport) claimSupportPatch(ctx context.Context, job supportPatchDelivery) (string, error) {
	resp, err := v.requestSupportPatch(ctx, http.MethodPost, "/claim", job.profile, job.tag, "", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	claim := resp.Header.Get(supportPatchClaim)
	if resp.StatusCode != http.StatusNoContent || !profileVaultHeaderMatches(resp.Header, supportPatchClaim, claim) ||
		!validSupportPatchClaim(claim) {
		return "", errSupportPatchTransport
	}
	return claim, nil
}

func (v *profileVaultTransport) ackSupportPatch(ctx context.Context, r supportPatchReceipt) error {
	if r.reference != v.reference || !validSupportPatchClaim(r.claim) {
		return errSupportPatchChanged
	}
	var body []byte
	switch r.outcome {
	case "applied":
		body = []byte(`{"outcome":"applied"}`)
	case "blocked":
		body = []byte(`{"outcome":"blocked"}`)
	case "retry":
		body = []byte(`{"outcome":"retry"}`)
	default:
		return errSupportPatchChanged
	}
	resp, err := v.requestSupportPatch(ctx, http.MethodPost, "/ack", r.profile, r.tag, r.claim, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return errSupportPatchTransport
	}
	return nil
}

func validSupportPatchClaim(claim string) bool {
	if len(claim) != base64.RawURLEncoding.EncodedLen(32) {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(claim)
	return err == nil && len(raw) == 32
}

func (v *profileVaultTransport) requestSupportPatch(ctx context.Context, method, path, profile, tag, claim string,
	payload []byte) (*http.Response, error) {
	if v.closed || !modpackSHA256Pattern.MatchString(profile) || (tag != "" && !validProfileVaultETag(tag)) {
		return nil, errSupportPatchTransport
	}
	req, err := http.NewRequestWithContext(ctx, method, v.endpoint+supportPatchQueuePath+path, bytes.NewReader(payload))
	if err != nil {
		return nil, errSupportPatchTransport
	}
	req.Header.Set("Authorization", "Bearer "+base64.RawURLEncoding.EncodeToString(v.capability[:]))
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set(supportPatchProfile, profile)
	if tag != "" {
		req.Header.Set("If-Match", tag)
	}
	if claim != "" {
		req.Header.Set(supportPatchClaim, claim)
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, errSupportPatchTransport
	}
	if !profileVaultHeaderMatches(resp.Header, profileVaultReference, v.reference) {
		resp.Body.Close()
		return nil, errSupportPatchTransport
	}
	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusPreconditionFailed || resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, errSupportPatchChanged
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, errSupportPatchTransport
	}
	return resp, nil
}
