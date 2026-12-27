package desktop

import (
	"context"
	"encoding/binary"
	"maps"
	"path"
	"slices"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/assembly"
)

// A synthetic managed DLL with one type and no custom attributes.
func runtimeCompanionFixture() []byte {
	u16, u32, u64 := binary.LittleEndian.PutUint16, binary.LittleEndian.PutUint32, binary.LittleEndian.PutUint64
	tables := make([]byte, 24+3*4+10+14+22)
	tables[4], tables[7] = 2, 1
	u64(tables[8:], 1<<0|1<<2|1<<32)
	u32(tables[24:], 1)
	u32(tables[28:], 1)
	u32(tables[32:], 1)
	typeDef := tables[46:60]
	u16(typeDef[4:], 1)
	u16(typeDef[10:], 1)
	u16(typeDef[12:], 1)
	meta := make([]byte, 32)
	copy(meta, "BSJB")
	u16(meta[4:], 1)
	u16(meta[6:], 1)
	u32(meta[12:], 12)
	copy(meta[16:], "v4.0.30319")
	u16(meta[30:], 3)
	streams := []struct {
		name string
		data []byte
	}{{"#~", tables}, {"#Strings", []byte("\x00Fixture\x00")}, {"#Blob", []byte{0}}}
	offset := 32 + 12 + 20 + 16
	for _, stream := range streams {
		meta = binary.LittleEndian.AppendUint32(meta, uint32(offset))
		meta = binary.LittleEndian.AppendUint32(meta, uint32(len(stream.data)))
		name := make([]byte, (len(stream.name)+4)&^3)
		copy(name, stream.name)
		meta = append(meta, name...)
		offset += (len(stream.data) + 3) &^ 3
	}
	for _, stream := range streams {
		meta = append(meta, stream.data...)
		for len(meta)%4 != 0 {
			meta = append(meta, 0)
		}
	}
	raw := localArchiveTestDLL()
	u32(raw[524:], uint32(len(meta)))
	copy(raw[584:], meta)
	return raw
}

func TestRuntimeInventoryUsesVerifiedAssemblyBytes(t *testing.T) {
	companion := runtimeCompanionFixture()
	if plugin, err := assembly.Inspect(companion); plugin || err != nil {
		t.Fatalf("test DLL should be a classifiable companion: %v %v", plugin, err)
	}
	required := append(slices.Clone(companion), 1)
	unknown := localArchiveTestDLL()
	dlls := map[string][]byte{
		sessionHostDir + bridgeDLL: required, sessionHostDir + "MP3Sharp.dll": companion,
		sessionHostDir + "LegacyPlugin.dll": unknown, "patchers/Fixture.dll": companion,
	}
	var files []sessionFile
	for name, data := range dlls {
		files = append(files, sessionFileRecord(name, data))
	}
	initial := sessionFilesDigest(files)
	read := func(_ context.Context, file sessionFile, _ int64) ([]byte, error) {
		return dlls[file.Path], nil
	}
	proof, err := runtimeInventoryProof(t.Context(), files, read)
	if err != nil || !maps.Equal(proof.expected, map[string]bool{syncDigest(required): true, syncDigest(unknown): true}) ||
		proof.companions != 1 || proof.unclassified != 1 || sessionFilesDigest(files) != initial {
		t.Fatalf("runtime inventory changed the reviewed digest or dropped a mandatory hash: %+v %v", proof, err)
	}
	if steamInviteMatches([]string{syncDigest(required)}, proof.expected) ||
		steamInviteMatches([]string{syncDigest(required), syncDigest(unknown), syncDigest(companion)}, proof.expected) {
		t.Fatal("runtime validation accepted a missing or unexpected plugin")
	}
	dlls[sessionHostDir+"MP3Sharp.dll"] = append(slices.Clone(companion), 2)
	if _, err := runtimeInventoryProof(t.Context(), files, read); err == nil {
		t.Fatal("changed companion bytes were admitted")
	}
}

func TestRuntimeInventoryHostAndStagedGuestKeepCompanions(t *testing.T) {
	app, host := newGuestSessionFixture(t, "host")
	companion := runtimeCompanionFixture()
	fileInF7Fixture(t, host, "plugins/FieldTerminal/MP3Sharp.dll", string(companion))
	library, _, err := loadPackLibrary(app.dir)
	if err != nil {
		t.Fatal(err)
	}
	items := slices.Clone(library.Activations[host.Name()].Active.Items)
	if _, err := snapshotSteamHostHashes(t.Context(), host.Name(), "manual", items); err == nil {
		t.Fatal("a new unpinned companion was admitted to the host")
	}
	items = append(items, packItem{ID: "mp3sharp", Role: "required", SHA256: syncDigest(companion)})
	manifest, files, err := app.snapshotHostSession(t.Context(), host.Name(), "manual", items)
	if err != nil {
		t.Fatal(err)
	}
	var seen bool
	for _, file := range manifest.Files {
		seen = seen || (path.Base(file.Path) == "MP3Sharp.dll" && file.matches(companion))
	}
	if !seen {
		t.Fatal("the companion disappeared from the signed file inventory")
	}
	hostProof, _, err := snapshotSteamHostInventory(t.Context(), host.Name(), "manual", items)
	if err != nil || hostProof.companions != 1 || hostProof.expected[syncDigest(companion)] {
		t.Fatalf("host required a runtime entry for the verified companion: %+v %v", hostProof, err)
	}
	stage, err := app.prepareSessionStage(t.Context(), host.Name(), "manual", manifest, nil, files, nil)
	if err != nil {
		t.Fatal(err)
	}
	guestProof, err := app.proveStagedRuntime(t.Context(), stage)
	if err != nil || guestProof.companions != 1 || !maps.Equal(guestProof.expected, hostProof.expected) {
		t.Fatalf("guest proof diverged from the proved host runtime: %+v %v", guestProof, err)
	}
}

func TestRuntimeInventoryInitialGuestRequiresFreshExactMenuProof(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	now := time.Now()
	hash := syncDigest([]byte("required"))
	job := &initializationJob{
		running: true, view: initializationView{Phase: "launching"},
		savedManager:  selectedManager(app.config, app.config.Root),
		guestExpected: map[string]bool{hash: true}, guestStarted: now, guestExistingGame: "current",
	}
	app.initialization = job
	menu := steamInviteBridgeForm{Session: "other", Context: &steamInviteContext{Phase: "menu"}, Loaded: []string{hash}}
	app.mu.Lock()
	defer app.mu.Unlock()
	app.observeInitialGuestRuntimeLocked(menu, now)
	if job.guestVerifiedGame != "" {
		t.Fatal("another running game was accepted")
	}
	menu.Session = "current"
	app.observeInitialGuestRuntimeLocked(menu, now.Add(-time.Second))
	if job.guestVerifiedGame != "" {
		t.Fatal("an earlier inventory observation was accepted")
	}
	menu.Loaded = []string{hash, syncDigest([]byte("extra"))}
	app.observeInitialGuestRuntimeLocked(menu, now)
	if job.guestVerifiedGame != "" || !job.guestMismatch {
		t.Fatal("an unexpected plugin was admitted or the mismatch was not recorded")
	}
	menu.Loaded = []string{hash}
	app.observeInitialGuestRuntimeLocked(menu, now)
	if job.guestVerifiedGame != "current" {
		t.Fatal("a fresh exact inventory did not verify")
	}
	menu.Loaded = nil
	app.observeInitialGuestRuntimeLocked(menu, now)
	if job.guestVerifiedGame != "" {
		t.Fatal("an empty poll preserved stale runtime proof")
	}
}
