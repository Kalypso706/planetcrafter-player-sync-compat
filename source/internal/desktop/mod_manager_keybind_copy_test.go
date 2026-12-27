package desktop

import (
	"bytes"
	"path"
	"strings"
	"testing"
)

const (
	architectCopyTestDLL = "plugins/Architect/files/ARCHITECT.dll"
	architectCopyTestCfg = "plugins/Architect/files/ARCHITECT_keybinds.json"
)

func TestModManagerGeneratedKeybindsRequireReviewedAdjacentDLL(t *testing.T) {
	nested := path.Join(path.Dir(architectCopyTestDLL), "Presets", managerArchitectKeybinds)
	foreign := "plugins/AnotherMod/" + managerArchitectKeybinds
	files := nativeFiles{architectCopyTestCfg: []byte("{}"), nested: []byte("{}"), foreign: []byte("{}")}
	pkg := nativePackage{Files: map[string]string{
		architectCopyTestDLL: strings.Repeat("a", 64), architectCopyTestCfg: syncDigest(files[architectCopyTestCfg]),
		nested: syncDigest(files[nested]), foreign: syncDigest(files[foreign]),
	}}
	pkg.Key = nativeKey(pkg.Files)
	if omitted := stripModManagerKeybindAsset(&pkg, files); omitted != "" {
		t.Fatal("unreviewed DLL changed the package inventory")
	}
	pkg.Files[architectCopyTestDLL] = sessionArchitectSHA
	pkg.Key = nativeKey(pkg.Files)
	originalKey := pkg.Key
	if omitted := stripModManagerKeybindAsset(&pkg, files); omitted != architectCopyTestCfg {
		t.Fatal("expected only the generated adjacent setting to be excluded", omitted)
	}
	if files[architectCopyTestCfg] != nil || files[nested] == nil || files[foreign] == nil ||
		pkg.Files[architectCopyTestCfg] != "" || pkg.Files[nested] == "" || pkg.Files[foreign] == "" ||
		pkg.Key == originalKey || pkg.Key != nativeKey(pkg.Files) {
		t.Fatal("the package digest must exclude the generated file and still cover its remaining assets")
	}
	ambiguous := nativePackage{Files: map[string]string{"plugins/duplicate/ARCHITECT.dll": sessionArchitectSHA}}
	if _, member := modManagerArchitectKeybindPath([]nativePackage{pkg, ambiguous}); member != "" {
		t.Fatal("multiple copies of the plugin create an ambiguous settings location")
	}
}

func TestModManagerGeneratedKeybindsValidateBoundedShape(t *testing.T) {
	for _, invalid := range []string{
		`[]`, `{}{}`, `{"SD_Activate":{"kb":"C","kb":"V"}}`,
		`{"SD_Activate":{"kb":true}}`, `{"SD_Activate":{"kb":null}}`,
		`{"SD_Activate":{"script":"C"}}`, `{"SD_Activate":{"controller":"../../../x"}}`,
		`{"SD_Activate":{"kb":"` + strings.Repeat("V", managerArchitectKeybindLimit) + `"}}`,
	} {
		if err := validateModManagerKeybinds([]byte(invalid)); err == nil {
			t.Fatal("accepted malformed or oversized local settings")
		}
	}
	if err := validateModManagerKeybinds([]byte(`{"_comment":"Settings","SD_Activate":{"kb":"LeftAlt","controller":"LT_RightStickPress"},"SD_RadiusMode":{"kb":"T"}}`)); err != nil {
		t.Fatal(err)
	}
}

func TestModManagerGeneratedKeybindsPreserveBytesAndRejectLinkedFiles(t *testing.T) {
	root := openModManagerPackageFixture(t, t.TempDir())
	raw := "\xef\xbb\xbf{\r\n  \"SD_Activate\": {\"kb\": \"V\"}\r\n}\r\n"
	fileInF7Fixture(t, root, architectCopyTestCfg, raw)
	actual, err := readModManagerKeybindFile(t.Context(), root, architectCopyTestCfg)
	if err != nil || !bytes.Equal(actual, []byte(raw)) {
		t.Fatal("did not preserve the local key bindings byte for byte", err)
	}
	t.Run("unexpected DLL", func(t *testing.T) {
		fileInF7Fixture(t, root, architectCopyTestDLL, "different assembly")
		if _, err := copyModManagerKeybindFile(t.Context(), root.Name(), architectCopyTestDLL, architectCopyTestCfg); err == nil {
			t.Fatal("copied settings from beside a different DLL")
		}
	})
	t.Run("linked settings", func(t *testing.T) {
		if err := root.Link(architectCopyTestCfg, "linked-settings"); err != nil {
			t.Skip("filesystem hard links unavailable")
		}
		if _, err := readModManagerKeybindFile(t.Context(), root, architectCopyTestCfg); err == nil {
			t.Fatal("accepted a settings file with a second hard link")
		}
		if err := root.Remove("linked-settings"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("redirected settings", func(t *testing.T) {
		if err := root.Rename(architectCopyTestCfg, "settings.json"); err != nil {
			t.Fatal(err)
		}
		if err := root.Symlink("../../../settings.json", architectCopyTestCfg); err != nil {
			t.Skip("filesystem symbolic links unavailable")
		}
		if _, err := readModManagerKeybindFile(t.Context(), root, architectCopyTestCfg); err == nil {
			t.Fatal("accepted redirected settings")
		}
	})
}
