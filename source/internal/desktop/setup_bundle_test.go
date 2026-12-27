package desktop

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func setupFixtureSHA(data string) string {
	hash := sha256.Sum256([]byte(data))
	return hex.EncodeToString(hash[:])
}

func setupFixtureArchive(t *testing.T, members ...string) setupBundleArchive {
	t.Helper()
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for i := 0; i < len(members); i += 2 {
		writer, err := archive.Create(members[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(members[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return setupBundleArchive{Data: buf.String(), SHA256: setupFixtureSHA(buf.String())}
}

func TestVerifyBundledBridge(t *testing.T) {
	const dll = "test F7 plugin payload"
	fixture := func(t *testing.T, manifestVersion string) setupBundleSource {
		t.Helper()
		direct := setupFixtureArchive(t, bridgeDLL, dll)
		return setupBundleSource{
			Version: "0.4.0",
			DLLSHA:  setupFixtureSHA(dll),
			Stamp:   setupBundleStamp + "0.4.0",
			Archives: map[string]setupBundleArchive{
				"vortex":      direct,
				"modconfmenu": direct,
				"thunderstore": setupFixtureArchive(t,
					"manifest.json", `{"name":"PlanetCrafterPlayerSync","version_number":"`+manifestVersion+`"}`,
					"README.md", "instructions", "icon.png", "icon", "plugins/"+bridgeDLL, dll),
			},
		}
	}
	t.Run("matching archives", func(t *testing.T) {
		source := fixture(t, "0.4.0")
		result, err := verifyBundledBridge(source)
		if err != nil {
			t.Fatal(err)
		}
		if result.Version != source.Version || result.DLLSHA != source.DLLSHA || string(result.DLL) != dll {
			t.Fatalf("unexpected bridge metadata: %s %s", result.Version, result.DLLSHA)
		}
		for manager, part := range source.Archives {
			if string(result.Archives[manager]) != part.Data {
				t.Fatalf("%s archive changed", manager)
			}
		}
	})
	for _, test := range []struct {
		name   string
		change func(t *testing.T, s *setupBundleSource)
		reason string
	}{
		{"standard build", func(_ *testing.T, s *setupBundleSource) {
			*s = setupBundleSource{}
		}, "no bundled"},
		{"missing archive", func(_ *testing.T, s *setupBundleSource) {
			delete(s.Archives, "modconfmenu")
		}, "missing"},
		{"tampered ZIP", func(_ *testing.T, s *setupBundleSource) {
			part := s.Archives["vortex"]
			part.Data += "invalid"
			s.Archives["vortex"] = part
		}, "archive SHA-256"},
		{"different DLL", func(t *testing.T, s *setupBundleSource) {
			s.Archives["modconfmenu"] = setupFixtureArchive(t, bridgeDLL, "other plugin")
		}, "plugin SHA-256"},
		{"duplicate root DLL", func(t *testing.T, s *setupBundleSource) {
			s.Archives["vortex"] = setupFixtureArchive(t, bridgeDLL, dll, bridgeDLL, dll)
		}, "one root-level"},
		{"different version", func(t *testing.T, s *setupBundleSource) {
			s.Archives["thunderstore"] = fixture(t, "0.3.2").Archives["thunderstore"]
		}, "manifest identity"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := fixture(t, "0.4.0")
			test.change(t, &source)
			if _, err := verifyBundledBridge(source); err == nil || !strings.Contains(err.Error(), test.reason) {
				t.Fatalf("expected %q error, got %v", test.reason, err)
			}
		})
	}
}
