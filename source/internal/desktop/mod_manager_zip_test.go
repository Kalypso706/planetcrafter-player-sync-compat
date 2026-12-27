package desktop

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestModManagerZIPReviewAndStore(t *testing.T) {
	plugin := managerPluginFixture("local.test.sample", "Sample", "2.0.1")
	companion := runtimeCompanionFixture()
	data := makeLocalArchiveTestZIP(t,
		localArchiveTestMember{"BepInEx/plugins/Sample.dll", plugin, 0600},
		localArchiveTestMember{"BepInEx/plugins/Support.dll", companion, 0600},
		localArchiveTestMember{"BepInEx/plugins/Assets/demo", []byte("asset"), 0600},
		localArchiveTestMember{"manifest.json", []byte(`{"version_number":"2.0.1","dependencies":["Account-Core-1.0.0"]}`), 0600},
	)
	review, err := reviewManagerZIP(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	const folder = managerZIPDir + "/sample/"
	expected := []string{folder + "Assets/demo", folder + "Sample.dll", folder + "Support.dll"}
	if review.Name != "Sample" || review.Version != "2.0.1" || review.Digest != syncDigest(data) ||
		!slices.Equal(review.Files, expected) || !slices.Equal(review.Dependencies, []string{"Account-Core-1.0.0"}) {
		t.Fatalf("ZIP review mismatched %+v", review)
	}
	dir := t.TempDir()
	if _, err := storeManagerZIP(t.Context(), dir, data, syncDigest([]byte("different ZIP"))); err == nil {
		t.Fatal("differently reviewed bytes were accepted")
	}
	if _, err := os.Lstat(filepath.Join(dir, "Managed")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a stale review created Managed storage")
	}
	pkg, err := storeManagerZIP(t.Context(), dir, data, review.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Key != review.PackageSHA256 || len(pkg.Plugins) != 1 || pkg.Plugins[0].ID != "local.test.sample" ||
		pkg.Plugins[0].File != expected[1] || pkg.Files[expected[1]] != syncDigest(plugin) ||
		pkg.Files[expected[2]] != syncDigest(companion) {
		t.Fatalf("Stored package mismatched %+v", pkg)
	}
	if _, err := storeManagerZIP(t.Context(), dir, data, review.Digest); err != nil {
		t.Fatalf("same ZIP should reuse the verified package %v", err)
	}
	home, err := openLocalInstallRoot(filepath.Join(dir, "Managed"))
	if err != nil {
		t.Fatal(err)
	}
	defer home.Close()
	stored := readManagedInventoryPackage(t.Context(), home, pkg.Key)
	if stored.Label != "Sample" || len(stored.Plugins) != 1 || stored.Plugins[0].ID != "local.test.sample" {
		t.Fatalf("Stored package lost metadata %+v", stored)
	}
	if err := home.WriteFile("packages/"+pkg.Key+"/"+expected[2], []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := storeManagerZIP(t.Context(), dir, data, review.Digest); err == nil {
		t.Fatal("reviewed archive reused corrupted storage")
	}
}

func TestModManagerZIPRejectsUnsafeOrUnsupportedPackages(t *testing.T) {
	valid := localArchiveTestMember{"Plugin/SomePlugin.dll", managerPluginFixture("com.test.one", "Example", "1.2.0"), 0600}
	multidll := makeLocalArchiveTestZIP(t, valid,
		localArchiveTestMember{"Plugin/Companion.dll", runtimeCompanionFixture(), 0600},
	)
	if _, err := parseLocalArchive(multidll); err == nil {
		t.Fatal("the legacy single-DLL ZIP flow accepted a multi-DLL archive")
	}
	for _, test := range []struct {
		name    string
		members []localArchiveTestMember
	}{
		{"traversal", []localArchiveTestMember{valid, {"Plugin/../../outside", nil, 0600}}},
		{"companion only", []localArchiveTestMember{{"Support.dll", runtimeCompanionFixture(), 0600}}},
		{"unreadable metadata", []localArchiveTestMember{valid, {"Plugin/Invalid.dll", localArchiveTestDLL(), 0600}}},
		{"duplicate assembly name", []localArchiveTestMember{valid, {"Plugin/sub/SomePlugin.dll", runtimeCompanionFixture(), 0600}}},
		{"duplicate identity", []localArchiveTestMember{valid, {"Plugin/Other.dll", managerPluginFixture("COM.TEST.ONE", "Another", "1.2.1"), 0600}}},
		{"misplaced companion", []localArchiveTestMember{valid, {"Elsewhere/Companion.dll", runtimeCompanionFixture(), 0600}}},
		{"protected identity under new name", []localArchiveTestMember{{"Another.dll", managerPluginFixture(bridgeGUID, "Player Sync", "1.2.0"), 0600}}},
		{"protected file", []localArchiveTestMember{valid, {"Plugin/ModConfMenu.dll", runtimeCompanionFixture(), 0600}}},
		{"protected patcher", []localArchiveTestMember{valid, {"Plugin/ModConfMenu.Patcher.dll", runtimeCompanionFixture(), 0600}}},
		{"executable asset", []localArchiveTestMember{valid, {"Plugin/command.cmd", []byte("echo hello"), 0600}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			zip := makeLocalArchiveTestZIP(t, test.members...)
			if _, err := reviewManagerZIP(t.Context(), zip); err == nil {
				t.Fatal("ZIP should fail review")
			}
		})
	}
}

func TestModManagerZIPReviewsFlatManifest(t *testing.T) {
	zip := makeLocalArchiveTestZIP(t,
		localArchiveTestMember{"Sample.dll", managerPluginFixture("com.test.flat", "Sample", "1.2.0"), 0600},
		localArchiveTestMember{"manifest.json", []byte(`{"version_number":"1.2.1","dependencies":["Account-Core-1.0.0"]}`), 0600},
		localArchiveTestMember{"Assets/manifest.json", []byte(`{"version_number":"asset schema version"}`), 0600},
	)
	review, err := reviewManagerZIP(t.Context(), zip)
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{managerZIPDir + "/sample/Assets/manifest.json", managerZIPDir + "/sample/Sample.dll"}
	if review.Version != "1.2.0" || !slices.Equal(review.Files, expected) ||
		!slices.Equal(review.Dependencies, []string{"Account-Core-1.0.0"}) {
		t.Fatalf("Flat ZIP review mismatched %+v", review)
	}
}

// The fixture encodes one BepInPlugin declaration in ECMA-335 metadata.
// Its body is never loaded as an assembly.
func managerPluginFixture(guid, name, version string) []byte {
	u16 := binary.LittleEndian.PutUint16
	u32 := binary.LittleEndian.PutUint32
	u64 := binary.LittleEndian.PutUint64
	short := binary.LittleEndian.AppendUint16
	writeUint := binary.LittleEndian.AppendUint32

	prolog := []byte{1, 0}
	for _, value := range []string{guid, name, version} {
		prolog = append(prolog, byte(len(value)))
		prolog = append(prolog, value...)
	}
	prolog = append(prolog, 0, 0)
	ctor := []byte{6, 0x20, 3, 1, 0x0e, 0x0e, 0x0e}
	blobs := []byte{0}
	blobs = append(blobs, byte(len(prolog)))
	blobs = append(blobs, prolog...)
	ctorIndex := uint16(len(blobs))
	blobs = append(blobs, ctor...)

	stringsData := []byte("\x00BepInPlugin\x00BepInEx\x00.ctor\x00Fixture\x00")
	module := make([]byte, 10)
	u16(module[2:], 27)
	typeRef := short(short(short(nil, 6), 1), 13)
	typeDef := make([]byte, 14)
	u16(typeDef[4:], 27)
	u16(typeDef[10:], 1)
	u16(typeDef[12:], 1)
	member := short(short(short(nil, 9), 21), ctorIndex)
	attr := short(short(short(nil, 1<<5|3), 1<<3|3), 1)
	assembly := make([]byte, 22)
	u16(assembly[18:], 27)
	assemblyRef := make([]byte, 20)
	u16(assemblyRef[14:], 13)
	tableData := make([]byte, 24)
	tableData[4], tableData[7] = 2, 1
	u64(tableData[8:], 1<<0|1<<1|1<<2|1<<10|1<<12|1<<32|1<<35)
	rows := [][]byte{module, typeRef, typeDef, member, attr, assembly, assemblyRef}
	for range rows {
		tableData = writeUint(tableData, 1)
	}
	for _, data := range rows {
		tableData = append(tableData, data...)
	}

	meta := make([]byte, 32)
	copy(meta, "BSJB")
	u16(meta[4:], 1)
	u16(meta[6:], 1)
	u32(meta[12:], 12)
	copy(meta[16:], "v4.0.30319")
	u16(meta[30:], 3)
	offset := 32 + 12 + 20 + 16
	streams := []struct {
		name string
		data []byte
	}{{"#~", tableData}, {"#Strings", stringsData}, {"#Blob", blobs}}
	for _, stream := range streams {
		meta = writeUint(meta, uint32(offset))
		meta = writeUint(meta, uint32(len(stream.data)))
		padded := make([]byte, (len(stream.name)+4)&^3)
		copy(padded, stream.name)
		meta = append(meta, padded...)
		offset += (len(stream.data) + 3) &^ 3
	}
	for _, stream := range streams {
		meta = append(meta, stream.data...)
		for len(meta)%4 != 0 {
			meta = append(meta, 0)
		}
	}
	image := localArchiveTestDLL()
	u32(image[524:], uint32(len(meta)))
	copy(image[584:], meta)
	return image
}
