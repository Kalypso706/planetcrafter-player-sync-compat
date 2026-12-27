package desktop

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"io/fs"
	"os"
	"testing"
)

const localArchiveTestSource = "https://www.nexusmods.com/planetcrafter/mods/197"

// This header-only fixture tests archive handling without loading an assembly.
func localArchiveTestDLL() []byte {
	data := make([]byte, 1024)
	copy(data[:2], "MZ")
	binary.LittleEndian.PutUint32(data[60:], 64)
	copy(data[64:68], "PE\x00\x00")
	binary.LittleEndian.PutUint16(data[70:], 1)
	binary.LittleEndian.PutUint16(data[84:], 224)
	binary.LittleEndian.PutUint16(data[86:], 0x2000)
	optional := data[88:]
	binary.LittleEndian.PutUint16(optional, 0x10b)
	binary.LittleEndian.PutUint32(optional[92:], 16)
	binary.LittleEndian.PutUint32(optional[208:], 0x2000)
	binary.LittleEndian.PutUint32(optional[212:], 72)
	section := optional[224:]
	binary.LittleEndian.PutUint32(section[12:], 0x2000)
	binary.LittleEndian.PutUint32(section[16:], 512)
	binary.LittleEndian.PutUint32(section[20:], 512)
	clr := data[512:]
	binary.LittleEndian.PutUint32(clr, 72)
	binary.LittleEndian.PutUint32(clr[8:], 0x2048)
	binary.LittleEndian.PutUint32(clr[12:], 16)
	copy(clr[72:], "BSJB")
	return data
}

type localArchiveTestMember struct {
	name string
	data []byte
	mode fs.FileMode
}

func makeLocalArchiveTestZIP(t *testing.T, members ...localArchiveTestMember) []byte {
	t.Helper()
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	for _, member := range members {
		header := &zip.FileHeader{Name: member.name, Method: zip.Store}
		header.SetMode(member.mode)
		body, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := body.Write(member.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestLocalArchivePreservesPluginAssets(t *testing.T) {
	dll := localArchiveTestDLL()
	data := makeLocalArchiveTestZIP(t,
		localArchiveTestMember{"Example Mod/", nil, fs.ModeDir},
		localArchiveTestMember{"Example Mod/Example.dll", dll, 0600},
		localArchiveTestMember{"Example Mod/asset_bundle", []byte("bundle"), 0600},
		localArchiveTestMember{"Example Mod/Presets/red.json", []byte("{}"), 0600},
	)
	archive, err := parseLocalArchive(data)
	if err != nil {
		t.Fatal(err)
	}
	if archive.ID != "example" || archive.SHA256 != localArchiveDigest(dll) ||
		archive.ArchiveSHA256 != localArchiveDigest(data) || len(archive.Files) != 3 ||
		string(archive.Files["asset_bundle"]) != "bundle" ||
		string(archive.Files["Presets/red.json"]) != "{}" {
		t.Fatal("review lost the DLL identity or assets")
	}
	for _, manager := range []string{"r2modman", "thunderstore", "vortex"} {
		t.Run(manager, func(t *testing.T) {
			packaged, err := archive.managerZIP(manager, localArchiveTestSource, "1.6.2")
			if err != nil {
				t.Fatal(err)
			}
			copy, err := parseLocalArchive(packaged)
			if err != nil {
				t.Fatal(err)
			}
			relative := ""
			if manager != "vortex" {
				relative = "example/"
				if copy.Version != "1.6.2" {
					t.Fatal("manager package version is missing")
				}
			}
			if len(copy.Files) != 3 || copy.SHA256 != archive.SHA256 ||
				!bytes.Equal(copy.Files[relative+"Example.dll"], dll) ||
				string(copy.Files[relative+"asset_bundle"]) != "bundle" ||
				string(copy.Files[relative+"Presets/red.json"]) != "{}" {
				t.Fatal("manager package changed the DLL or assets")
			}
		})
	}
	if _, err := archive.managerZIP("modconfmenu", localArchiveTestSource, ""); err == nil {
		t.Fatal("multi-file archive cannot be safely imported through F7")
	}
}

func TestLocalArchiveRejectsUnsafePathsAndNonPluginContent(t *testing.T) {
	dll := localArchiveTestMember{"Mod/Mod.dll", localArchiveTestDLL(), 0600}
	for _, extra := range []localArchiveTestMember{
		{"Mod/../../outside", nil, 0600},
		{"/Mod/absolute", nil, 0600},
		{`Mod\outside`, nil, 0600},
		{"Mod/file:stream", nil, 0600},
		{"Mod/con.txt", nil, 0600},
		{"Mod/asset ", nil, 0600},
		{"Mod/asset.", nil, 0600},
		{"Mod/asset", []byte("target"), os.ModeSymlink},
		{"Mod/link/", nil, os.ModeSymlink},
		{"mod/other", nil, 0600},
		{"Mod/Mod.dll/other", nil, 0600},
		{"Mod/Mod.dll", nil, 0600},
		{"Mod/Mod2.dll", nil, 0600},
		{"outside", nil, 0600},
		{"Mod/helper.exe", nil, 0600},
	} {
		t.Run(extra.name, func(t *testing.T) {
			data := makeLocalArchiveTestZIP(t, dll, extra)
			if _, err := parseLocalArchive(data); err == nil {
				t.Fatal("invalid archive accepted")
			}
		})
	}
	corrupt := localArchiveTestDLL()
	corrupt[512+72] = 'X'
	if _, err := parseLocalArchive(makeLocalArchiveTestZIP(t, localArchiveTestMember{"Mod.dll", corrupt, 0600})); err == nil {
		t.Fatal("an invalid CLR header passed review")
	}
	data := makeLocalArchiveTestZIP(t, dll)
	index := bytes.Index(data, dll.data)
	if index < 0 {
		t.Fatal("fixture uses uncompressed archive members")
	}
	data[index+600] ^= 0xff
	if _, err := parseLocalArchive(data); err == nil {
		t.Fatal("archive data with an invalid checksum passed review")
	}
}

func TestLocalArchiveManagerManifestAndF7Layout(t *testing.T) {
	const manifest = `{"name":"Mod","version_number":"1.6.2","dependencies":["BepInEx-BepInExPack-5.4.2305"]}`
	archive, err := parseLocalArchive(makeLocalArchiveTestZIP(t,
		localArchiveTestMember{"Package/manifest.json", []byte(manifest), 0600},
		localArchiveTestMember{"Package/BepInEx/plugins/Directory/Mod.dll", localArchiveTestDLL(), 0600},
	))
	if err != nil {
		t.Fatal(err)
	}
	if archive.Version != "1.6.2" || len(archive.dependencies) != 1 {
		t.Fatal("manager manifest metadata is missing")
	}
	if _, err := archive.managerZIP("r2modman", localArchiveTestSource, "1.0.0"); err == nil {
		t.Fatal("a conflicting version must not be written to a manager package")
	}
	data, err := archive.managerZIP("modconfmenu", localArchiveTestSource, "")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(reader.File) != 1 || reader.File[0].Name != "Mod.dll" {
		t.Fatal("F7 ZIP must contain a single DLL at its root")
	}
}
