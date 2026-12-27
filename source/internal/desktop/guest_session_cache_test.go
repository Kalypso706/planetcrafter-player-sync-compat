package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestGuestCacheReferencesOnlyPortableDLLs(t *testing.T) {
	f := newSteamReuseFixture(t)
	menu := sessionFileRecord(sessionHostDir+"MenuAlias.dll", localArchiveTestDLL())
	portable := sessionFileRecord(sessionHostDir+"Example.dll", append(localArchiveTestDLL(), byte(7)))
	looseRelease, ok := approvedGuestPackageRelease("weatherimpact")
	if !ok {
		t.Fatal("fixture requires a reviewed local-only package")
	}
	m := sessionManifest{Files: append(slices.Clone(f.manifest.Files),
		sessionFileRecord(sessionHostDir+"SameBytes.dll", f.bytes[portable.SHA256]),
		menu,
		sessionFile{Path: sessionHostDir + "HudMetrics.dll", SHA256: sessionHudDigest, Size: 1},
		sessionFile{Path: sessionHostDir + "WeatherImpact.dll", SHA256: looseRelease.looseDLLSHA, Size: 1},
		sessionFileRecord(sessionMenuDir+"theme.json", []byte("theme fixture")),
		sessionFileRecord(sessionPackageDir+sessionFieldTerminal+"/FieldTerminal.dll", append(localArchiveTestDLL(), byte(13))),
	)}
	if err := validateSessionManifest(m); err != nil {
		t.Fatal(err)
	}
	want := []guestCacheRef{{Digest: portable.SHA256, Size: portable.Size}}
	if got := guestCacheReferences(m); !slices.Equal(got, want) {
		t.Fatalf("cache references contain protected files or duplicate hashes: %v", got)
	}
	if got := guestCacheReferences(sessionManifest{Files: []sessionFile{portable}}); len(got) != 0 {
		t.Fatal("invalid manifest supplied cache references")
	}
}

func waitGuestCacheWorker(t *testing.T, a *App) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		a.mu.Lock()
		writing := a.guestCacheWriting
		a.mu.Unlock()
		if !writing {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("guest cache worker did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestGuestCacheRetainsStagedLocalDLL(t *testing.T) {
	f := newSteamReuseFixture(t)
	a, s := f.app, f.session
	stage, err := a.prepareSessionStage(t.Context(), s.root, s.manager, f.manifest, f.bytes, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stage.CacheHits != len(f.bytes) || stage.CacheMisses != 0 || stage.DownloadBytes != 0 {
		t.Fatal("retaining local files changed the transfer counters")
	}
	waitGuestCacheWorker(t, a)
	want := guestCacheReferences(f.manifest)
	verified, err := a.guestCacheVerify(t.Context(), want)
	if err != nil || len(want) != 1 || len(verified) != 1 || !verified[want[0]] {
		t.Fatalf("verified locally sourced DLL was not retained: %v, %v", verified, err)
	}
	cached, missing, err := a.sessionCachePlan(t.Context(), f.manifest)
	if err != nil || !bytes.Equal(cached[want[0].Digest], f.bytes[want[0].Digest]) ||
		len(cached) != 1 || len(missing) != len(f.bytes)-1 {
		t.Fatalf("local reuse also retained protected files or failed to return the cached DLL: %v", err)
	}
}

func TestGuestCacheFromAcceptedSteamReuseRequiresFreshTrust(t *testing.T) {
	f := newSteamReuseFixture(t)
	a, s := f.app, f.session
	f.poll(f.loaded, false, time.Now())
	match, err := a.inspectSteamGuestReuse(t.Context(), s, f.manifest, f.items)
	if err != nil || match.kind != steamReuseExact {
		t.Fatalf("installed fixture could not supply an exact runtime match: %v", err)
	}
	a.retainSteamGuestCache(s, f.manifest, match, sessionStage{})
	waitGuestCacheWorker(t, a)
	refs := guestCacheReferences(f.manifest)
	verified, err := a.guestCacheVerify(t.Context(), refs)
	if err != nil || len(verified) != 0 {
		t.Fatalf("an unaccepted session filled the guest cache: %v", err)
	}
	a.sessionUpdate(s, func(view *guestSessionView) { view.Phase = "joining" })
	a.retainSteamGuestCache(s, f.manifest, match, sessionStage{})
	waitGuestCacheWorker(t, a)
	verified, err = a.guestCacheVerify(t.Context(), refs)
	if err != nil || len(refs) != 1 || !verified[refs[0]] {
		t.Fatalf("accepted running game did not retain its portable DLL: %v", err)
	}
	// Another invitation still needs a trusted source. A matching cached
	// digest alone cannot supply the independently approved build.
	if err := f.root.Remove("plugins/Example.dll"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.steamGuestFilePlan(t.Context(), s, f.manifest, emptyPackLibrary()); err == nil {
		t.Fatal("cache entry authorized an untrusted guest file")
	}
	trusted, _, err := loadPackLibrary(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	have, missing, err := a.steamGuestFilePlan(t.Context(), s, f.manifest, trusted)
	if err != nil || len(missing) != 0 || !bytes.Equal(have[refs[0].Digest], f.bytes[refs[0].Digest]) {
		t.Fatalf("pinned guest file did not reuse the previously verified bytes: %v, %v", missing, err)
	}
}

func TestGuestCacheFromPreviouslyPreparedSteamReuse(t *testing.T) {
	f := newSteamReuseFixture(t)
	a, s := f.app, f.session
	// Simulate a prepared session from before local-file retention existed.
	a.sessionParent = nil
	stage, err := a.prepareSessionStage(t.Context(), s.root, s.manager, f.manifest, f.bytes, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.sessionParent = t.Context()
	stage.launched = true
	a.sessionUpdate(s, func(view *guestSessionView) { view.Phase = "joining" })
	changed := stage
	changed.hostManifest = "wrong manifest"
	a.retainSteamGuestCache(s, f.manifest, steamGuestReuse{}, changed)
	waitGuestCacheWorker(t, a)
	want := guestCacheReferences(f.manifest)
	got, err := a.guestCacheVerify(t.Context(), want)
	if err != nil || len(got) != 0 {
		t.Fatalf("a different prepared session supplied cached bytes: %v, %v", got, err)
	}
	a.retainSteamGuestCache(s, f.manifest, steamGuestReuse{}, stage)
	waitGuestCacheWorker(t, a)
	got, err = a.guestCacheVerify(t.Context(), want)
	if err != nil || len(want) != 1 || !got[want[0]] {
		t.Fatalf("with a matching receipt the prepared files were not retained: %v, %v", got, err)
	}
}

func TestGuestCacheVerificationHandlesPrunedAndCorruptFiles(t *testing.T) {
	a := newPackExchangeTestApp(t, "")
	raw := append(localArchiveTestDLL(), byte(22))
	other := append(localArchiveTestDLL(), byte(23))
	kept := sessionFileRecord(sessionHostDir+"Example.dll", raw)
	ref := guestCacheRef{Digest: kept.SHA256, Size: kept.Size}
	if err := a.saveSessionCache(t.Context(), map[string][]byte{ref.Digest: raw}); err != nil {
		t.Fatal(err)
	}
	// Keep the first entry fresh and exercise the actual storage limit.
	cache, err := a.privateSessionDir(sessionCacheDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	cachePath := filepath.Join(a.dir, sessionCacheDir)
	pruned := guestCacheRef{Digest: syncDigest(other), Size: int64(len(other))}
	loc := filepath.Join(cachePath, pruned.Digest+".blob")
	if err := os.WriteFile(loc, other, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(loc, old, old); err != nil {
		t.Fatal(err)
	}
	for i := range sessionCacheFileCap - 1 {
		name := syncDigest([]byte(fmt.Sprintf("cache fixture %d", i))) + ".blob"
		if err := cache.WriteFile(name, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := pruneSessionCache(cache); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Stat(pruned.Digest + ".blob"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the oldest blob survived eviction", err)
	}
	refs := []guestCacheRef{ref, ref, pruned}
	verified, err := a.guestCacheVerify(t.Context(), refs)
	if err != nil || len(verified) != 1 || !verified[ref] {
		t.Fatalf("pruned entry or duplicate counted as a separate hit: %v, %v", verified, err)
	}
	loc = filepath.Join(cachePath, ref.Digest+".blob")
	if err := a.retainGuestCacheFiles(t.Context(), []sessionFile{kept}, func(context.Context, sessionFile) ([]byte, error) {
		t.Error("retention re-read a deployed file despite having identical cached bytes")
		return nil, os.ErrNotExist
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loc, other, 0600); err != nil {
		t.Fatal(err)
	}
	if verified, err := a.guestCacheVerify(t.Context(), refs); err != nil || len(verified) != 0 {
		t.Fatalf("wrong contents passed cache verification: %v, %v", verified, err)
	}
	if _, err := a.guestCacheVerify(t.Context(), []guestCacheRef{{Digest: "../bad", Size: 1}}); err == nil {
		t.Fatal("cache inspection accepted an invalid digest")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.guestCacheVerify(canceled, refs); !errors.Is(err, context.Canceled) {
		t.Fatal("expired cache inspection did not stop", err)
	}
	if err := a.retainGuestCacheFiles(t.Context(), []sessionFile{kept}, func(context.Context, sessionFile) ([]byte, error) {
		return other, nil
	}); err == nil {
		t.Fatal("a file that changed after verification could be retained")
	}
}
