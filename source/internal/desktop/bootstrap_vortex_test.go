package desktop

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVortexBootstrapHeartbeatBelongsToRunningProcess(t *testing.T) {
	now := time.Unix(1000, 0)
	original := vortexBootstrapProcess{pid: 101, started: now.Add(-time.Minute)}
	restarted := vortexBootstrapProcess{pid: 102, started: now.Add(-time.Second)}
	stale := now.Add(-2 * time.Second).UnixMilli()
	fresh := now.Add(-500 * time.Millisecond).UnixMilli()
	if !vortexBootstrapStamp(now, original, stale) || !vortexBootstrapStamp(now, restarted, fresh) {
		t.Fatal("current deployment evidence rejected")
	}
	if vortexBootstrapStamp(now, vortexBootstrapProcess{}, fresh) || vortexBootstrapStamp(now, restarted, stale) {
		t.Fatal("a stopped or restarted manager inherited previous evidence")
	}
	if vortexBootstrapStamp(now, original, now.Add(10*time.Second).UnixMilli()) ||
		vortexBootstrapStamp(now.Add(2*time.Minute), original, stale) {
		t.Fatal("future or expired deployment evidence accepted")
	}
}

func TestVortexBootstrapConfirmsUnreportedActiveDeployment(t *testing.T) {
	for _, test := range []struct {
		active, deployed string
		want             bool
	}{
		{"", "", false},
		{"original", "original", false},
		{"original", "", true},
		{"original", "other", true},
	} {
		p := vortexGameProfiles{ActiveID: test.active, DeployedID: test.deployed}
		if got := vortexMustConfirmDeployment(p); got != test.want {
			t.Errorf("active %q, deployed %q: got %t, want %t", test.active, test.deployed, got, test.want)
		}
	}
}

func TestVortexBootstrapArchivePreservesPathsAndContents(t *testing.T) {
	files := map[string][]byte{
		"winhttp.dll":                 []byte("native"),
		"doorstop_config.ini":         []byte("[General]"),
		"BepInEx/core/Mono.Cecil.dll": []byte("core"),
		"BepInEx/" + manualSetupPath:  []byte("bridge"),
	}
	raw, err := encodeVortexBootstrapArchive(files)
	if err != nil {
		t.Fatal(err)
	}
	again, err := encodeVortexBootstrapArchive(files)
	if err != nil || !bytes.Equal(raw, again) {
		t.Fatal("archive encoding must preserve a stable checksum")
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(reader.File) != len(files) {
		t.Fatal("missing Vortex archive members", err)
	}
	for _, member := range reader.File {
		if len(member.Name) <= len(vortexBootstrapPrefix) || member.Name[:len(vortexBootstrapPrefix)] != vortexBootstrapPrefix {
			t.Fatalf("unexpected member %q", member.Name)
		}
		f, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, readErr := io.ReadAll(f)
		if err := f.Close(); readErr != nil || err != nil || !bytes.Equal(data, files[member.Name[len(vortexBootstrapPrefix):]]) {
			t.Fatalf("incorrect dependency payload for %q", member.Name)
		}
	}
}

func TestVortexBootstrapLoaderReuse(t *testing.T) {
	gameDir, staging := t.TempDir(), t.TempDir()
	game, err := os.OpenRoot(gameDir)
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	profile := vortexGameProfiles{Path: gameDir, ActiveID: "original", DeployedID: "original",
		GameID: "planetcrafter", Instance: "vortex", StagingPath: staging}
	loader := map[string][]byte{"winhttp.dll": []byte("loader"), "BepInEx/core/BepInEx.dll": []byte("core")}
	mods := map[string][]byte{"BepInEx/plugins/Local-PlayerSync/PlayerSyncPlugin.dll": []byte("bridge")}
	if source, err := selectVortexBootstrapLoader(game, profile, mods, loader); source != "" || err != nil {
		t.Fatal("a clean game should accept a loader", source, err)
	}
	const owner = "BepInEx-5.4.23.6"
	type deployed struct {
		Source  string `json:"source"`
		RelPath string `json:"relPath"`
	}
	install := func(folder, file string) {
		t.Helper()
		relative := filepath.ToSlash(filepath.Join(folder, file))
		target := filepath.Join(gameDir, folder)
		staged := filepath.Join(staging, owner, file)
		if err := os.MkdirAll(target, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staged, loader[relative], 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(staged, filepath.Join(target, file)); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(map[string]any{
			"version": 1, "instance": profile.Instance, "gameId": profile.GameID,
			"targetPath": target, "stagingPath": staging, "deploymentMethod": "hardlink_activator",
			"files": []deployed{{Source: owner, RelPath: file}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, "vortex.deployment.bepinex.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(staging, owner), 0700); err != nil {
		t.Fatal(err)
	}
	install(".", "winhttp.dll")
	if _, err := selectVortexBootstrapLoader(game, profile, mods, loader); err == nil {
		t.Fatal("partial loader was accepted")
	}
	install("BepInEx/core", "BepInEx.dll")
	if source, err := selectVortexBootstrapLoader(game, profile, mods, loader); source != owner || err != nil {
		t.Fatal("expected Vortex loader reuse", source, err)
	}
	if err := os.Remove(filepath.Join(gameDir, "winhttp.dll")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gameDir, "winhttp.dll"), loader["winhttp.dll"], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := selectVortexBootstrapLoader(game, profile, mods, loader); err == nil {
		t.Fatal("an ordinary copy was accepted as a Vortex hardlink")
	}
	if err := os.Remove(filepath.Join(gameDir, "winhttp.dll")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(staging, owner, "winhttp.dll"), filepath.Join(gameDir, "winhttp.dll")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, owner, "BepInEx.dll"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := selectVortexBootstrapLoader(game, profile, mods, loader); err == nil {
		t.Fatal("mismatched loader was accepted")
	}
}
