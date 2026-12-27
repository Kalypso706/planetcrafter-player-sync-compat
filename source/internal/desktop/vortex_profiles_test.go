package desktop

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeVortexProfilesFixture(t *testing.T, dir string, snapshot vortexProfilesSnapshot) {
	t.Helper()
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, vortexProfilesFile), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadVortexProfileGame(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	gameDir := filepath.Join(t.TempDir(), "Planet Crafter")
	staging := t.TempDir()
	_, missing := loadVortexProfileGame(dir, gameDir, now)
	if missing.Fresh || len(missing.Profiles) != 0 || !strings.Contains(missing.Problem, "Install") {
		t.Fatalf("expected installation help, got %+v", missing)
	}
	snapshot := vortexProfilesSnapshot{Schema: 1, UpdatedMS: now.UnixMilli(), Games: []vortexGameProfiles{
		{Path: filepath.Join(t.TempDir(), "Other installation"), Profiles: []vortexProfile{{"other", "Other installation"}}},
		{Path: gameDir + string(os.PathSeparator), Profiles: []vortexProfile{{"Base-1", "Base Game"}, {"Coop_2", "Co-op"}},
			ActiveID: "Coop_2", DeployedID: "Coop_2", GameID: "planetcrafter", StagingPath: staging, Instance: "local-1"},
	}}
	writeVortexProfilesFixture(t, dir, snapshot)
	game, current := loadVortexProfileGame(dir, gameDir, now)
	if !current.Fresh || current.ActiveID != "Coop_2" || current.DeployedID != "Coop_2" ||
		current.Problem != "" || len(current.Profiles) != 2 || game.StagingPath != staging {
		t.Fatalf("wrong selected game profile list: %+v", current)
	}
	game, stale := loadVortexProfileGame(dir, gameDir, now.Add(vortexProfilesAge+time.Second))
	if stale.Fresh || stale.ActiveID != "" || stale.DeployedID != "" || len(stale.Profiles) != 2 ||
		stale.Problem == "" || game.StagingPath != "" {
		t.Fatalf("stale deployment must never be trusted: %+v", stale)
	}
	_, unrelated := loadVortexProfileGame(dir, t.TempDir(), now)
	if unrelated.Fresh || len(unrelated.Profiles) != 0 || unrelated.Problem == "" {
		t.Fatalf("unrelated install received profile names: %+v", unrelated)
	}
}

func TestDecodeVortexProfileSnapshotRejectsInvalidMetadata(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	cases := map[string]func(*vortexProfilesSnapshot){
		"schema":           func(s *vortexProfilesSnapshot) { s.Schema++ },
		"future":           func(s *vortexProfilesSnapshot) { s.UpdatedMS = now.Add(time.Minute).UnixMilli() },
		"empty timestamp":  func(s *vortexProfilesSnapshot) { s.UpdatedMS = 0 },
		"relative game":    func(s *vortexProfilesSnapshot) { s.Games[0].Path = "subdir" },
		"relative staging": func(s *vortexProfilesSnapshot) { s.Games[0].StagingPath = "../staging" },
		"duplicate game":   func(s *vortexProfilesSnapshot) { s.Games = append(s.Games, s.Games[0]) },
		"duplicate profile": func(s *vortexProfilesSnapshot) {
			s.Games[0].Profiles = append(s.Games[0].Profiles, s.Games[0].Profiles[0])
		},
		"unlisted active":      func(s *vortexProfilesSnapshot) { s.Games[0].ActiveID = "unknown" },
		"unlisted deployed":    func(s *vortexProfilesSnapshot) { s.Games[0].DeployedID = "unknown" },
		"unsafe ID":            func(s *vortexProfilesSnapshot) { s.Games[0].Profiles[0].ID = "../one" },
		"control character":    func(s *vortexProfilesSnapshot) { s.Games[0].Profiles[0].Name = "bad\nname" },
		"missing profile list": func(s *vortexProfilesSnapshot) { s.Games[0].Profiles = nil },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			input := vortexProfilesSnapshot{Schema: 1, UpdatedMS: now.UnixMilli(), Games: []vortexGameProfiles{
				{Path: dir, Profiles: []vortexProfile{{"id", "Profile"}}, ActiveID: "id", DeployedID: "id"},
			}}
			change(&input)
			data, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeVortexProfiles(data, now); err == nil {
				t.Fatal("invalid snapshot accepted")
			}
		})
	}
	if _, err := decodeVortexProfiles([]byte(`{"schema":1}{}`), now); err == nil {
		t.Fatal("trailing JSON accepted")
	}
}

func TestReadVortexProfileSnapshotRejectsLinksAndOversize(t *testing.T) {
	t.Run("oversize", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, vortexProfilesFile), make([]byte, vortexProfilesLimit+1), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readVortexProfiles(dir); err == nil {
			t.Fatal("oversized file accepted")
		}
	})
	for kind, link := range map[string]func(string, string) error{"symlink": os.Symlink, "hardlink": os.Link} {
		t.Run(kind, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "other.json")
			if err := os.WriteFile(target, []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := link(target, filepath.Join(dir, vortexProfilesFile)); err != nil {
				t.Skipf("link fixture unavailable: %v", err)
			}
			if _, err := readVortexProfiles(dir); err == nil {
				t.Fatal("linked file accepted")
			}
		})
	}
}

func TestVortexProfilesRouteScopesNamesToSavedLocalVortexSelection(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	snapshotDir := filepath.Join(dir, "PlanetCrafterPlayerSync")
	if err := os.Mkdir(snapshotDir, 0700); err != nil {
		t.Fatal(err)
	}
	root := temporaryRoot(t)
	app, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	staging := t.TempDir()
	writeVortexProfilesFixture(t, snapshotDir, vortexProfilesSnapshot{
		Schema: 1, UpdatedMS: time.Now().UnixMilli(), Games: []vortexGameProfiles{{
			Path: filepath.Dir(app.config.Root), Profiles: []vortexProfile{{"selected", "My Vortex profile"}},
			ActiveID: "selected", DeployedID: "", GameID: "planetcrafter", Instance: "private-instance", StagingPath: staging,
		}},
	})
	request := func(remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://"+app.address+"/api/vortex-profiles", nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := request("127.0.0.1:49152")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "My Vortex profile") {
		t.Fatalf("unselected manager received Vortex names: %d %s", rec.Code, rec.Body)
	}
	app.config.Managers[app.config.Root] = "vortex"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	rec = request("192.0.2.10:49152")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback discovery returned %d", rec.Code)
	}
	rec = request("127.0.0.1:49152")
	var view vortexProfilesView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != http.StatusOK ||
		!view.Fresh || len(view.Profiles) != 1 || view.Profiles[0].Name != "My Vortex profile" ||
		view.ActiveID != "selected" || view.DeployedID != "" {
		t.Fatalf("saved Vortex selection received wrong response: %d %s", rec.Code, rec.Body)
	}
	for _, private := range []string{"private-instance", "staging_path", "game_id", "planetcrafter"} {
		if strings.Contains(rec.Body.String(), private) {
			t.Fatalf("profile response included private deployment metadata %q", private)
		}
	}
}
