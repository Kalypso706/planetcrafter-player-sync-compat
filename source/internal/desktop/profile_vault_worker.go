package desktop

import (
	"cmp"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"time"

	"planetcrafter-player-sync/internal/profilevault"
)

const (
	profileVaultPullInterval = 5 * time.Minute
	profileVaultCheckpoint   = 5 * time.Minute
	profileVaultRenewal      = 24 * time.Hour
	profileVaultCycleTimeout = 25 * time.Second
)

type profileVaultJob struct {
	owner          [32]byte
	generation     uint64
	scope          workflowScope
	deleting       bool
	doc            vaultDocument
	etag           string
	pull           bool
	lastWrite      time.Time
	observed       map[string]vaultProfile
	reasons        map[profileVaultReasonTarget]string
	captureProblem string
}

func (a *App) watchProfileVault(ctx context.Context) {
	ticker := time.NewTicker(profileVaultPollInterval)
	defer ticker.Stop()
	for {
		a.runProfileVaultCycle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-a.profileVault.wake:
		case <-ticker.C:
		}
	}
}

func (a *App) beginProfileVaultJobLocked(now time.Time) (profileVaultJob, bool) {
	v := &a.profileVault
	if v.cancel != nil || !v.hasOwner || a.config.Server != defaultService ||
		(!a.config.ProfileVaultEnabled && !a.config.ProfileVaultDelete) {
		return profileVaultJob{}, false
	}
	job := profileVaultJob{
		owner: v.owner, generation: v.generation, scope: a.workflowScopeLocked(),
		deleting: a.config.ProfileVaultDelete, doc: v.doc, etag: v.etag,
		pull:      v.forcePull || v.pulledAt.IsZero() || now.Sub(v.pulledAt) >= profileVaultPullInterval,
		lastWrite: v.lastWrite, observed: maps.Clone(v.observed), reasons: maps.Clone(v.reasons),
	}
	v.forcePull = false
	return job, true
}

func (a *App) profileVaultJobCurrentLocked(job profileVaultJob) bool {
	return a.profileVault.generation == job.generation && a.profileVault.hasOwner &&
		a.config.Server == defaultService && a.config.ProfileVaultDelete == job.deleting &&
		(a.config.ProfileVaultEnabled || job.deleting)
}

func (a *App) profileVaultScopeCurrent(ctx context.Context, job profileVaultJob) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	current := ctx.Err() == nil && a.profileVaultJobCurrentLocked(job) && job.scope == a.workflowScopeLocked()
	if !current {
		a.vaultCountLocked("superseded scans")
	}
	return current
}

func (a *App) runProfileVaultCycle(parent context.Context) {
	if parent.Err() != nil {
		return
	}
	now := time.Now()
	a.mu.Lock()
	job, ok := a.beginProfileVaultJobLocked(now)
	if !ok {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(parent, profileVaultCycleTimeout)
	a.profileVault.cancel = cancel
	a.mu.Unlock()
	defer func() {
		cancel()
		clear(job.owner[:])
		a.mu.Lock()
		a.profileVault.cancel = nil
		a.mu.Unlock()
	}()
	if !job.deleting {
		a.collectProfileVault(ctx, &job)
	}
	if !a.profileVaultScopeCurrent(ctx, job) {
		return
	}
	build := a.profileVaultFactory
	if build == nil {
		build = func(owner []byte) (profileVaultRemote, error) {
			return newProfileVaultTransport(owner)
		}
	}
	remote, err := build(job.owner[:])
	if err != nil {
		a.profileVaultFailure(job, err)
		return
	}
	defer remote.Close()
	if job.deleting {
		a.deleteProfileVault(ctx, job, remote)
		return
	}
	a.syncProfileVault(ctx, job, remote, now)
}

func (a *App) collectProfileVault(ctx context.Context, job *profileVaultJob) {
	keyBytes, err := hkdf.Key(sha256.New, job.owner[:], nil, "player-sync/vault/v1/local-profile-id", len(job.owner))
	if err != nil {
		return
	}
	var key [32]byte
	copy(key[:], keyBytes)
	clear(keyBytes)
	defer clear(key[:])
	capture := a.profileVaultCapture
	if capture == nil {
		capture = a.captureVaultProfile
	}
	profile, err := capture(ctx, key)
	var observations []vaultProfile
	if err == nil && validVaultObservation(profile) {
		observations = append(observations, profile)
	}
	if a.profileVaultCapture == nil && ctx.Err() == nil {
		managed, err := a.captureManagedVaultProfile(ctx, key)
		ok := validVaultObservation(managed)
		warning := err != nil || (managed.ID != "" && !ok)
		a.noteOnce("Managed profile state not verified", "warn",
			"The selected Player Sync Managed copy could not be verified. Its saved server state was kept.", warning)
		if ok {
			observations = append(observations, managed)
		}
	}
	if len(observations) == 0 {
		a.profileVaultCaptureFailed(job)
		return
	}
	for _, observed := range observations {
		if !job.retainObservation(observed) {
			job.captureProblem = "capacity"
			a.mu.Lock()
			a.vaultCountLocked("observations exceeding the local queue")
			a.mu.Unlock()
		}
	}
	a.mu.Lock()
	if a.profileVaultJobCurrentLocked(*job) && job.scope == a.workflowScopeLocked() {
		a.profileVault.observed = job.observed
	}
	a.mu.Unlock()
}

func validVaultObservation(profile vaultProfile) bool {
	return profile.ID != "" && (vaultDocument{Schema: 1, SupportAccess: true, Profiles: []vaultProfile{profile}}).valid(time.Now())
}

func (a *App) profileVaultCaptureFailed(job *profileVaultJob) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.profileVaultJobCurrentLocked(*job) {
		return
	}
	a.vaultCountLocked("capture failures")
	if job.scope.root == "" {
		job.captureProblem = "waiting-for-profile"
		return
	}
	job.captureProblem = "invalid"
	a.noteProfileVaultLocked("invalid", "Player Sync could not verify the selected profile inventory. The server copy remains available.")
}

func (job *profileVaultJob) retainObservation(observed vaultProfile) bool {
	if _, exists := job.observed[observed.ID]; !exists && len(job.observed) >= profilevault.MaxProfiles {
		return false
	}
	if previous, exists := job.observed[observed.ID]; exists {
		observed = mergeVaultProfile(previous, observed)
		// Runtime evidence carried forward through an offline scan still
		// belongs to this pending snapshot. Preserve it when merging with
		// the server's older snapshot.
		previousRuntime := make(map[string]bool, len(previous.Mods))
		for _, mod := range previous.Mods {
			previousRuntime[mod.ID] = mod.runtimeObserved
		}
		for i := range observed.Mods {
			if previousRuntime[observed.Mods[i].ID] {
				observed.Mods[i].runtimeObserved = true
			}
		}
	}
	// Keep pending captures bounded even during a prolonged outage.
	var bytes int
	for id, profile := range job.observed {
		if id != observed.ID {
			data, _ := json.Marshal(profile)
			bytes += len(data)
		}
	}
	data, err := json.Marshal(observed)
	if err != nil || bytes+len(data) > profilevault.MaxBytes {
		return false
	}
	if job.observed == nil {
		job.observed = make(map[string]vaultProfile)
	}
	job.observed[observed.ID] = observed
	return true
}

func pullProfileVault(ctx context.Context, remote profileVaultRemote) (vaultDocument, string, error) {
	data, etag, err := remote.Get(ctx)
	if errors.Is(err, errProfileVaultAbsent) {
		return vaultDocument{Schema: 1, SupportAccess: true, Profiles: []vaultProfile{}}, "", nil
	}
	if err != nil {
		return vaultDocument{}, "", err
	}
	defer clear(data)
	if profilevault.Validate(data) != nil {
		return vaultDocument{}, "", errProfileVaultInvalid
	}
	var doc vaultDocument
	if err := json.Unmarshal(data, &doc); err != nil || etag == "" {
		return vaultDocument{}, "", errProfileVaultInvalid
	}
	return doc, etag, nil
}

func (a *App) syncProfileVault(ctx context.Context, job profileVaultJob, remote profileVaultRemote, now time.Time) {
	doc, etag := job.doc, job.etag
	for i := 0; i < 3; i++ {
		if !a.profileVaultScopeCurrent(ctx, job) {
			return
		}
		if job.pull || i > 0 {
			var err error
			doc, etag, err = pullProfileVault(ctx, remote)
			if err != nil {
				a.profileVaultFailure(job, err)
				return
			}
			a.acceptProfileVaultPull(job, doc, etag, remote.Reference(), now)
		}
		next, appliedReasons, removedReasons, err := mergeProfileVaultJob(doc, job)
		if err != nil {
			a.profileVaultFailure(job, err)
			return
		}
		keepalive := now.Sub(profileVaultLastWrite(job, doc)) >= profileVaultRenewal
		checkpoint := profileVaultCheckpointDue(next, doc)
		meaningful := !equivalentProfileVault(next, doc)
		if len(next.Profiles) == 0 || (!meaningful && !checkpoint && !keepalive) {
			a.finishProfileVaultSync(job, doc, etag, remote.Reference(), append(removedReasons, appliedReasons...), false, now)
			return
		}
		data, err := json.Marshal(next)
		if len(data) > profilevault.MaxBytes {
			a.profileVaultFailure(job, errProfileVaultCapacity)
			return
		}
		if err != nil || profilevault.Validate(data) != nil {
			a.profileVaultFailure(job, errProfileVaultInvalid)
			return
		}
		if !a.profileVaultScopeCurrent(ctx, job) {
			clear(data)
			return
		}
		tag, err := remote.Put(ctx, data, etag)
		clear(data)
		if errors.Is(err, errProfileVaultConflict) {
			a.mu.Lock()
			a.vaultCountLocked("write conflicts")
			a.mu.Unlock()
			continue
		}
		if err != nil {
			a.profileVaultFailure(job, err)
			return
		}
		a.finishProfileVaultSync(job, next, tag, remote.Reference(), append(removedReasons, appliedReasons...), true, now)
		return
	}
	a.profileVaultFailure(job, errProfileVaultConflict)
}

func profileVaultLastWrite(job profileVaultJob, doc vaultDocument) time.Time {
	if !job.lastWrite.IsZero() {
		return job.lastWrite
	}
	var latest int64
	for _, profile := range doc.Profiles {
		latest = max(latest, profile.ObservedAt)
	}
	return time.UnixMilli(latest)
}

func profileVaultCheckpointDue(next, old vaultDocument) bool {
	for _, profile := range next.Profiles {
		index := profileVaultIndex(old, profile.ID)
		if index >= 0 && profile.LastPlayedAt-old.Profiles[index].LastPlayedAt >= profileVaultCheckpoint.Milliseconds() {
			return true
		}
	}
	return false
}

func mergeProfileVaultJob(doc vaultDocument, job profileVaultJob) (vaultDocument, []profileVaultReasonTarget, []profileVaultReasonTarget, error) {
	next := vaultDocument{Schema: 1, SupportAccess: true, Profiles: slices.Clone(doc.Profiles)}
	if next.Profiles == nil {
		next.Profiles = []vaultProfile{}
	}
	for _, profile := range job.observed {
		index := profileVaultIndex(next, profile.ID)
		if index < 0 {
			if len(next.Profiles) >= profilevault.MaxProfiles {
				return vaultDocument{}, nil, nil, errProfileVaultCapacity
			}
			next.Profiles = append(next.Profiles, profile)
		} else {
			next.Profiles[index] = mergeVaultProfile(next.Profiles[index], profile)
		}
	}
	slices.SortFunc(next.Profiles, func(a, b vaultProfile) int { return cmp.Compare(a.ID, b.ID) })
	var applied, skipped []profileVaultReasonTarget
	for target, reason := range job.reasons {
		index := profileVaultIndex(next, target.profile)
		if index < 0 {
			skipped = append(skipped, target)
			continue
		}
		profile := &next.Profiles[index]
		profile.Mods = slices.Clone(profile.Mods)
		if annotateVaultMod(profile, target.mod, reason) {
			applied = append(applied, target)
		} else {
			skipped = append(skipped, target)
		}
	}
	return next, applied, skipped, nil
}

func equivalentProfileVault(a, b vaultDocument) bool {
	project := func(doc vaultDocument) vaultDocument {
		doc.Profiles = slices.Clone(doc.Profiles)
		for index := range doc.Profiles {
			p := &doc.Profiles[index]
			p.ObservedAt, p.LastPlayedAt = 0, 0
			p.filesComplete, p.packagesComplete, p.settingsComplete = false, false, false
			p.settingsByID = nil
			p.runtimeSession, p.runtimeSequence = "", 0
			p.Mods = slices.Clone(p.Mods)
			for mod := range p.Mods {
				row := &p.Mods[mod]
				row.ObservedAt, row.LastUsedAt = 0, 0
				row.runtimeObserved = false
				if row.LastUsed != nil {
					used := *row.LastUsed
					used.At = 0
					row.LastUsed = &used
				}
			}
		}
		return doc
	}
	return reflect.DeepEqual(project(a), project(b))
}

func (a *App) acceptProfileVaultPull(job profileVaultJob, doc vaultDocument, etag, reference string, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.profileVaultJobCurrentLocked(job) {
		v := &a.profileVault
		v.doc, v.etag, v.pulledAt = doc, etag, now
		if etag == "" {
			v.reference = ""
			v.updatedAt = time.Time{}
			v.lastWrite = time.Time{}
		} else {
			v.reference = reference
			v.updatedAt = profileVaultLastWrite(job, doc)
		}
		a.vaultCountLocked("server reads")
	}
}

func (a *App) finishProfileVaultSync(job profileVaultJob, doc vaultDocument, etag, reference string,
	handledReasons []profileVaultReasonTarget, wrote bool, now time.Time,
) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.profileVaultJobCurrentLocked(job) {
		return
	}
	v := &a.profileVault
	for _, target := range handledReasons {
		if v.reasons[target] == job.reasons[target] {
			delete(v.reasons, target)
		}
	}
	if wrote {
		v.doc, v.etag, v.reference = doc, etag, reference
		v.updatedAt, v.lastWrite = now, now
		v.pulledAt = now
		v.observed = nil
		a.vaultCountLocked("saves acknowledged")
	} else {
		a.vaultCountLocked("saves coalesced")
	}
	if job.captureProblem != "" {
		v.status = job.captureProblem
	} else if etag == "" {
		v.status = "waiting-for-profile"
	} else {
		v.status = "saved"
	}
}

func (a *App) profileVaultFailure(job profileVaultJob, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.profileVaultJobCurrentLocked(job) {
		return
	}
	a.profileVault.forcePull = true
	a.vaultCountLocked("cycles failed")
	switch {
	case job.deleting:
		a.noteProfileVaultLocked("delete-failed", "The server has not confirmed profile record deletion. Player Sync will try again.")
	case errors.Is(err, errProfileVaultInvalid):
		a.noteProfileVaultLocked("invalid", "Player Sync could not verify the profile record.")
	case errors.Is(err, errProfileVaultCapacity):
		a.noteProfileVaultLocked("capacity", "The profile record reached its storage limit.")
	default:
		a.noteProfileVaultLocked("unavailable", "Player Sync could not sync the profile record. It will try again.")
	}
}

var errProfileVaultCapacity = errors.New("profile record reached its capacity")

func (a *App) deleteProfileVault(ctx context.Context, job profileVaultJob, remote profileVaultRemote) {
	for i := 0; i < 3; i++ {
		if !a.profileVaultScopeCurrent(ctx, job) {
			return
		}
		data, tag, err := remote.Get(ctx)
		clear(data)
		if errors.Is(err, errProfileVaultAbsent) {
			a.finishProfileVaultDelete(job)
			return
		}
		if err == nil {
			if !a.profileVaultScopeCurrent(ctx, job) {
				return
			}
			err = remote.Delete(ctx, tag)
		}
		if err == nil || errors.Is(err, errProfileVaultAbsent) {
			a.finishProfileVaultDelete(job)
			return
		}
		if !errors.Is(err, errProfileVaultConflict) {
			a.profileVaultFailure(job, err)
			return
		}
		a.mu.Lock()
		a.vaultCountLocked("delete conflicts")
		a.mu.Unlock()
	}
	a.profileVaultFailure(job, errProfileVaultConflict)
}

func (a *App) finishProfileVaultDelete(job profileVaultJob) {
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.profileVaultJobCurrentLocked(job) {
		return
	}
	c := a.config
	c.ProfileVaultDelete = false
	if err := a.save(c); err != nil {
		a.vaultCountLocked("deletion preference saves failed")
		a.noteProfileVaultLocked("delete-failed", "The server removed the profile record. Player Sync could not save the local setting.")
		return
	}
	a.config = c
	a.clearProfileVaultLocked(false)
	a.profileVault.status = "deleted"
	a.vaultCountLocked("deletions acknowledged")
}
