package desktop

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fileInF7Fixture(t *testing.T, root *os.Root, name, text string) {
	t.Helper()
	path := filepath.Join(root.Name(), filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestF7BridgeOwnershipInMixedProfile(t *testing.T) {
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "../mods.yml", "- name: Unrelated-Mod\n")
	if v := inspectF7(root, "", false); !v.F7Export || v.F7Ownership != "absent" {
		t.Fatalf("a clean mixed profile should allow first install: %+v", v)
	}
	path := "plugins/Local-PlayerSync/" + bridgeDLL
	fileInF7Fixture(t, root, path, "bridge fixture")
	if v := inspectF7(root, "", false); !v.F7Claim || v.F7Export || v.F7Ownership != "unclaimed" {
		t.Fatalf("existing bridge needs owner confirmation: %+v", v)
	}
	if v := inspectF7(root, path, false); !v.F7Export || !v.F7Release || v.F7Ownership != "modconfmenu" {
		t.Fatalf("confirmed bridge should be exportable: %+v", v)
	}
	fileInF7Fixture(t, root, "../mods.yml", "- name: Local-PlayerSync\n")
	if v := inspectF7(root, path, false); v.F7Claim || v.F7Export || !v.F7Release || v.F7Ownership != "external" {
		t.Fatalf("manager ownership should supersede F7 claim: %+v", v)
	}
	fileInF7Fixture(t, root, "plugins/"+bridgeDLL, "duplicate")
	if v := inspectF7(root, path, false); v.F7Claim || v.F7Export || v.F7Ownership != "ambiguous" {
		t.Fatalf("duplicate should block exports: %+v", v)
	}
}

func TestF7ManagerConfigEvidence(t *testing.T) {
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "config/modconfmenu.disabled-paths.json", `{"paths":["plugins/PlayerSyncPlugin.dll"]}`)
	if v := inspectF7(root, "", false); !v.F7Export || v.F7Disabled {
		t.Fatalf("stale disabled-paths should not override GUID configuration: %+v", v)
	}
	fileInF7Fixture(t, root, "config/modconfmenu.disabled.json", `{"version":1,"guids":["LOCAL.PLANETCRAFTER.PLAYERSYNC"]}`)
	if v := inspectF7(root, "", false); v.F7Export || !v.F7Disabled {
		t.Fatalf("GUID disable should prevent export: %+v", v)
	}
	fileInF7Fixture(t, root, "config/modconfmenu.disabled.json", `{"version":1,"guids":[]}`)
	fileInF7Fixture(t, root, "config/modconfmenu-imports/pending.json", `{"version":1,"entries":[{"staged":"Z:\\home\\user\\staged.dll","target":"C:\\Games\\BepInEx\\plugins\\PlayerSyncPlugin.dll"}]}`)
	if v := inspectF7(root, "", false); v.F7Export || !v.F7Pending {
		t.Fatalf("Proton import path should match bridge: %+v", v)
	}
	fileInF7Fixture(t, root, "config/modconfmenu-imports/pending.json", `{"version":1,"entries":[{"staged":"staged.dll","target":"plugins/Other.dll"}]}`)
	if v := inspectF7(root, "", false); !v.F7Export || v.F7Pending {
		t.Fatalf("other plugins' pending imports should not affect the bridge: %+v", v)
	}
	fileInF7Fixture(t, root, "config/modconfmenu-imports/pending.json", `{"version":2,"entries":[]}`)
	if v := inspectF7(root, "", false); v.F7Export || v.F7Problem == "" {
		t.Fatalf("unknown pending schema should block export: %+v", v)
	}
}

func TestF7EvidenceAcrossLargeLog(t *testing.T) {
	root := temporaryRoot(t)
	first := "[Info   : BepInEx] Loading [PlanetCrafter Player Sync 0.3.0]\n" +
		"[Info   : PlanetCrafter Player Sync] F7 report actions ready. Drafts are reviewed in Player Sync.\n"
	log := first + strings.Repeat("[Info   : Unity Log] unrelated log line\n", 7000)
	fileInF7Fixture(t, root, "LogOutput.log", log)
	if v := inspectF7(root, "", true); !v.F7Loaded || !strings.Contains(v.F7Evidence, "registered") {
		t.Fatalf("load beyond the initial tail was missed: %+v", v)
	}
	fileInF7Fixture(t, root, "LogOutput.log", strings.ReplaceAll(log, "F7 report actions ready.", "ModConfMenu report actions ready."))
	if v := inspectF7(root, "", true); !v.F7Loaded || !strings.Contains(v.F7Evidence, "ModConfMenu") {
		t.Fatal("missing shortcut-independent ModConfMenu readiness evidence")
	}
	fileInF7Fixture(t, root, "LogOutput.log", log+"[Error  : PlanetCrafter Player Sync] F7 report actions could not be registered.\n")
	if v := inspectF7(root, "", true); v.F7Loaded || !strings.Contains(v.F7Evidence, "could not") {
		t.Fatalf("latest error marker was missed: %+v", v)
	}
}

func TestF7ArchiveStrictLayoutAndDigest(t *testing.T) {
	dll := "fixture bytes"
	makeZip := func(paths ...string) *zip.Reader {
		t.Helper()
		var data bytes.Buffer
		writer := zip.NewWriter(&data)
		for _, path := range paths {
			f, err := writer.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte(dll)); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		r, err := zip.NewReader(bytes.NewReader(data.Bytes()), int64(data.Len()))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	digest := fixtureDigest([]byte(dll))
	if err := checkF7Archive(makeZip(bridgeDLL), digest); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []*zip.Reader{makeZip("plugins/" + bridgeDLL), makeZip(bridgeDLL, "README.md"), makeZip("playersyncplugin.dll")} {
		if err := checkF7Archive(bad, digest); err == nil {
			t.Fatal("unsafe F7 archive accepted")
		}
	}
	if err := checkF7Archive(makeZip(bridgeDLL), strings.Repeat("0", 64)); err == nil {
		t.Fatal("F7 archive with mismatching DLL digest accepted")
	}
}
