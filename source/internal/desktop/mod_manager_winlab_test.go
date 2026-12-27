//go:build windows

package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const winLabModManagerPath = "/api/mod-manager"

type winLabModManagerRun struct {
	SourceRoot   string `json:"source_root"`
	ProfileRoot  string `json:"profile_root"`
	Version      string `json:"version"`
	InitialCheck string `json:"initial_interval_check"`
}

type winLabModManagerClient struct {
	app    *App
	server *httptest.Server
}

func newWinLabModManagerClient(t *testing.T, ctx context.Context, dir, root string, initial bool) winLabModManagerClient {
	t.Helper()
	app, err := New(Options{Dir: dir, Root: root, Address: winLabIsolatedAddress,
		Server: "http://127.0.0.1:1", AutoProvision: false})
	if err != nil {
		t.Fatal(err)
	}
	if !sameSteamFolder(app.config.Root, root, "windows") {
		t.Fatal("The private monitor selected a different game location.")
	}
	if initial {
		app.config.Managers[app.config.Root] = "vortex"
		if err := app.save(app.config); err != nil {
			t.Fatal(err)
		}
	} else if selectedManager(app.config, app.config.Root) != "vortex" {
		t.Fatal("The private monitor did not reload the Vortex selection.")
	}
	app.sessionParent, app.gameOpen, app.gameState = ctx, false, "closed"
	app.sessionLocalOnly = true
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		return errors.New("WinLab Mod Manager integration tests capture the launch command only")
	}
	server := httptest.NewUnstartedServer(app.Handler())
	app.address = server.Listener.Addr().String()
	server.Start()
	t.Cleanup(server.Close)
	return winLabModManagerClient{app, server}
}

func (c winLabModManagerClient) call(t *testing.T, ctx context.Context, method, mediaType string, body io.Reader, authorized bool, want int) managerView {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, c.server.URL+winLabModManagerPath, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", c.server.URL)
	if authorized {
		req.Header.Set("X-CSRF-Token", c.app.csrf)
	}
	if mediaType != "" {
		req.Header.Set("Content-Type", mediaType)
	}
	res, err := c.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != want {
		var rejected struct{ Error string }
		_ = json.Unmarshal(raw, &rejected)
		t.Fatalf("Mod Manager %s status %d, want %d. %s", method, res.StatusCode, want, redact(rejected.Error))
	}
	var view managerView
	if res.StatusCode < 400 && json.Unmarshal(raw, &view) != nil {
		t.Fatal("Could not decode private Mod Manager response.")
	}
	return view
}

func (c winLabModManagerClient) get(t *testing.T, ctx context.Context) managerView {
	t.Helper()
	return c.call(t, ctx, http.MethodGet, "", nil, true, http.StatusOK)
}

func (c winLabModManagerClient) post(t *testing.T, ctx context.Context, form managerRequest, want int) managerView {
	t.Helper()
	body, err := json.Marshal(form)
	if err != nil {
		t.Fatal(err)
	}
	return c.call(t, ctx, http.MethodPost, "application/json", bytes.NewReader(body), true, want)
}

func (c winLabModManagerClient) archive(t *testing.T, ctx context.Context, action, revision, digest string, archive []byte) managerView {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for key, value := range map[string]string{"action": action, "revision": revision, "digest": digest} {
		if value != "" {
			if err := form.WriteField(key, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	file, err := form.CreateFormFile("file", "winlab-mod.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(archive); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return c.call(t, ctx, http.MethodPost, form.FormDataContentType(), &body, true, http.StatusOK)
}

func (c winLabModManagerClient) profile(t *testing.T, ctx context.Context) (modManagerRecord, nativeProfile) {
	t.Helper()
	record, _, err := c.app.readModManagerPointer(ctx, c.app.profileInventoryScopeLocked())
	if err != nil {
		t.Fatal(err)
	}
	profile, err := c.app.openModManagerProfile(ctx, record)
	if err != nil || !insideWinLabDirectory(c.app.dir, profile.Root) {
		t.Fatalf("Could not reopen the private Mod Manager profile: %v", err)
	}
	return record, profile
}

// TestWinLabModManagerRoundTrip exercises normal loopback requests against a
// private Mod Manager store. The supplied ZIP must be a standalone mod absent
// from WinLab's enabled Vortex packages.
func TestWinLabModManagerRoundTrip(t *testing.T) {
	base := os.Getenv("PLAYER_SYNC_TEST_WINLAB_MANAGER_HOME")
	if base == "" {
		t.Skip("set PLAYER_SYNC_TEST_WINLAB_MANAGER_HOME for the Windows Mod Manager rehearsal")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	requireWinLabGameClosed(t, ctx)
	archive := readWinLabModManagerZIP(t, os.Getenv("PLAYER_SYNC_TEST_WINLAB_MANAGER_ARCHIVE"))
	game, liveConfig := readWinLabActiveVortex(t)
	for _, live := range []string{game.Path, game.StagingPath, liveConfig, filepath.Join(filepath.Dir(liveConfig), "Vortex")} {
		if insideWinLabDirectory(live, base) {
			t.Fatal("The output directory must be outside the live game, Vortex and Player Sync state.")
		}
	}
	parent, err := openVortexAbsoluteDirectory(base)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	run, err := os.MkdirTemp(parent.Name(), winLabIsolatedPrefix+"manager-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("WinLab Mod Manager rehearsal directory: %s", run)
	sourceRoot, dir := filepath.Join(game.Path, "BepInEx"), filepath.Join(run, "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Preparation reads the connector snapshot from the monitor's state
	// directory. Copy only this verified discovery document into test state.
	connector, err := readVortexProfiles(liveConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, vortexProfilesFile), connector, 0600); err != nil {
		t.Fatal(err)
	}
	client := newWinLabModManagerClient(t, ctx, dir, sourceRoot, true)
	start := client.get(t, ctx)
	if start.Prepared || start.Revision == "" {
		t.Fatal("Expected an empty private Mod Manager store with a selectable Vortex source.")
	}
	prepare := managerRequest{Action: "prepare", Revision: start.Revision}
	request, _ := json.Marshal(prepare)
	client.call(t, ctx, http.MethodPost, "application/json", bytes.NewReader(request), false, http.StatusForbidden)
	view := client.post(t, ctx, prepare, http.StatusOK)
	if !view.Prepared || !view.CanPlay || len(view.Packages) == 0 {
		t.Fatal("Normal preparation did not produce a playable private profile.")
	}
	_, staged := client.profile(t, ctx)
	review := observeWinLabIsolatedDLLs(t, ctx, staged.Root, staged.Recovered)
	requireWinLabReconciledInventory(t, review)
	view = exerciseWinLabModManagerPackages(t, ctx, client, view, archive)
	client.server.Close()

	reloaded := newWinLabModManagerClient(t, ctx, dir, sourceRoot, false)
	reloadedView := reloaded.get(t, ctx)
	if reloadedView.Revision != view.Revision || !reloadedView.Prepared || !reloadedView.CanPlay ||
		!sameWinLabModManagerPackages(view.Packages, reloadedView.Packages) {
		t.Fatal("A fresh monitor did not read and reapply the same private package selection.")
	}
	_, staged = reloaded.profile(t, ctx)
	seedWinLabManagerConfigs(t, sourceRoot, staged.Root)
	view = exerciseWinLabModManagerSettings(t, ctx, reloaded)

	captured := make(chan modpackLaunchCommand, 1)
	reloaded.app.startLaunch = func(command modpackLaunchCommand, _ func(error)) error {
		select {
		case captured <- command:
			return nil
		default:
			return errors.New("duplicate rehearsal launch dispatch")
		}
	}
	reloaded.post(t, ctx, managerRequest{Action: "play", Revision: view.Revision}, http.StatusOK)
	var command modpackLaunchCommand
	select {
	case command = <-captured:
	case <-ctx.Done():
		t.Fatal("Mod Manager Play did not dispatch to the capture hook.")
	}
	_, staged = reloaded.profile(t, ctx)
	preloader := filepath.Join(staged.Root, "core", "BepInEx.Preloader.dll")
	if !strings.EqualFold(filepath.Base(command.executable), "steam.exe") ||
		!slices.Contains(command.args, preloader) || !slices.Contains(command.args, planetCrafterAppID) {
		t.Fatal("The reviewed Play command did not target the private preloader through Steam.")
	}
	finalReview := observeWinLabIsolatedDLLs(t, ctx, staged.Root, staged.Recovered)
	requireWinLabReconciledInventory(t, finalReview)
	requireWinLabReviewUnchanged(t, review, finalReview)
	writeWinLabJSON(t, run, "review.json", finalReview)
	writeWinLabJSON(t, run, "launch.json", winLabIsolatedCommand{command.executable, command.args})
	writeWinLabJSON(t, run, "manager-run.json", winLabModManagerRun{sourceRoot, staged.Root, DesktopVersion, "false"})
	t.Log("Verified prepare, disable, enable, review, install, remove, persisted reload, settings edit, conflict resolution and captured Steam Play.")
}

func readWinLabModManagerZIP(t *testing.T, path string) []byte {
	t.Helper()
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".zip") {
		t.Fatal("Set PLAYER_SYNC_TEST_WINLAB_MANAGER_ARCHIVE to an authorized local ZIP containing a mod absent from the staged selection.")
	}
	dir, err := openVortexAbsoluteDirectory(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	raw, present, err := readF7File(dir, filepath.Base(path), maxLocalZIPBytes)
	if err != nil || !present || len(raw) == 0 {
		t.Fatal("Could not safely read the local rehearsal ZIP.")
	}
	return raw
}

func exerciseWinLabModManagerPackages(t *testing.T, ctx context.Context, client winLabModManagerClient, view managerView, archive []byte) managerView {
	t.Helper()
	initial := slices.Clone(view.Packages)
	i := slices.IndexFunc(initial, func(p managerPackage) bool {
		return p.Enabled && !p.Protected && slices.ContainsFunc(p.Files, func(file string) bool {
			return modpackID(filepath.Base(file)) == "quickstore"
		})
	})
	if i == -1 {
		t.Fatal("The private selection needs a removable QuickStore package for the enable and disable rehearsal.")
	}
	selected := initial[i]
	view = client.post(t, ctx, managerRequest{Action: "disable", Revision: view.Revision, ID: selected.ID}, http.StatusOK)
	if !slices.ContainsFunc(view.Packages, func(p managerPackage) bool { return p.ID == selected.ID && !p.Enabled }) {
		t.Fatal("Disabled package remained enabled or disappeared from the selection.")
	}
	view = client.post(t, ctx, managerRequest{Action: "enable", Revision: view.Revision, ID: selected.ID}, http.StatusOK)
	if !sameWinLabModManagerPackages(initial, view.Packages) {
		t.Fatal("Re-enabling the package did not restore the original selection.")
	}
	reviewed := client.archive(t, ctx, "review", view.Revision, "", archive)
	if reviewed.Review == nil || reviewed.Review.Digest != setupDigest(archive) || len(reviewed.Review.Files) == 0 {
		t.Fatal("ZIP review did not return the expected local checksum and file inventory.")
	}
	if reviewed.Revision != view.Revision || !sameWinLabModManagerPackages(initial, reviewed.Packages) {
		t.Fatal("ZIP review changed the active package selection.")
	}
	view = client.archive(t, ctx, "install", view.Revision, reviewed.Review.Digest, archive)
	index := slices.IndexFunc(view.Packages, func(p managerPackage) bool {
		return !slices.ContainsFunc(initial, func(old managerPackage) bool { return old.ID == p.ID })
	})
	if index == -1 || len(view.Packages) != len(initial)+1 || !view.Packages[index].Enabled || view.Packages[index].Protected {
		t.Fatal("Verified ZIP install did not add exactly one ordinary enabled package.")
	}
	view = client.post(t, ctx, managerRequest{Action: "remove", Revision: view.Revision, ID: view.Packages[index].ID}, http.StatusOK)
	if !sameWinLabModManagerPackages(view.Packages, initial) {
		t.Fatal("Removing the test package did not restore the verified package selection.")
	}
	return view
}

func sameWinLabModManagerPackages(first, second []managerPackage) bool {
	if len(first) != len(second) {
		return false
	}
	for _, p := range first {
		if !slices.ContainsFunc(second, func(q managerPackage) bool {
			return q.ID == p.ID && q.Enabled == p.Enabled && q.Protected == p.Protected && slices.Equal(q.Files, p.Files)
		}) {
			return false
		}
	}
	return true
}

func seedWinLabManagerConfigs(t *testing.T, liveRoot, privateRoot string) {
	t.Helper()
	configSource := os.Getenv("PLAYER_SYNC_TEST_WINLAB_MANAGER_CONFIG_ROOT")
	if configSource == "" {
		configSource = liveRoot
	}
	private, err := openVortexAbsoluteDirectory(privateRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer private.Close()
	for _, name := range []string{"aedenthorn.AutoMine.cfg", "aedenthorn.ResourceScan.cfg"} {
		relative := "config/" + name
		if _, present, err := readF7File(private, relative, 64<<10); err == nil && present {
			continue
		} else if err != nil {
			t.Fatal("The generated setting file could not be verified.")
		}
		source, err := openVortexAbsoluteDirectory(configSource)
		if err != nil {
			t.Fatal(err)
		}
		raw, present, err := readF7File(source, relative, 64<<10)
		source.Close()
		if err != nil || !present || !bytes.Contains(bytes.ToLower(raw), []byte("## plugin guid: "+strings.ToLower(strings.TrimSuffix(name, ".cfg")))) {
			t.Fatalf("Missing clean generated configuration for %s. Set PLAYER_SYNC_TEST_WINLAB_MANAGER_CONFIG_ROOT to an earlier rehearsal BepInEx root.", name)
		}
		out, err := private.OpenFile(relative, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		n, writeErr := out.Write(raw)
		closeErr := out.Close()
		if writeErr != nil || closeErr != nil || n != len(raw) {
			t.Fatalf("Could not seed the private setting file: %v", errors.Join(writeErr, closeErr))
		}
	}
}

func winLabManagerSetting(t *testing.T, view managerView, key string) managerSetting {
	t.Helper()
	rows := make([]managerSetting, 0, 1)
	for _, row := range view.Settings {
		if row.Key == key && !row.ReadOnly {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("Expected one editable %s setting, found %d.", key, len(rows))
	}
	return rows[0]
}

func exerciseWinLabModManagerSettings(t *testing.T, ctx context.Context, client winLabModManagerClient) managerView {
	t.Helper()
	view := client.get(t, ctx)
	set := func(row managerSetting, value string) {
		t.Helper()
		view = client.post(t, ctx, managerRequest{Action: "set", Revision: view.Revision, ID: row.ID, Value: value}, http.StatusOK)
		if !strings.EqualFold(winLabManagerSetting(t, view, row.Key).Value, value) {
			t.Fatalf("Mod Manager did not read back the new %s value.", row.Key)
		}
	}
	interval := winLabManagerSetting(t, view, "IntervalCheck")
	set(interval, "true")
	set(winLabManagerSetting(t, view, "IntervalCheck"), "false")
	mine := winLabManagerSetting(t, view, "ManualCheckKey")
	scan := winLabManagerSetting(t, view, "ToggleScanningKey")
	if mine.Category != "binding" || scan.Category != "binding" || mine.Value == "" || strings.EqualFold(mine.Value, "none") {
		t.Fatal("AutoMine and ResourceScan must expose typed bindings for the conflict rehearsal.")
	}
	set(scan, mine.Value)
	if winLabManagerSetting(t, view, scan.Key).Status != "conflict" || winLabManagerSetting(t, view, mine.Key).Status != "conflict" {
		t.Fatal("Sharing the two gameplay bindings did not report a conflict.")
	}
	set(winLabManagerSetting(t, view, scan.Key), "None")
	if winLabManagerSetting(t, view, scan.Key).Status == "conflict" {
		t.Fatal("Unbinding the ResourceScan shortcut did not resolve its conflict.")
	}
	return view
}

// TestWinLabModManagerF7Readback verifies the edit after the operator changes
// IntervalCheck in F7 and closes the game normally.
func TestWinLabModManagerF7Readback(t *testing.T) {
	run := os.Getenv("PLAYER_SYNC_TEST_WINLAB_MANAGER_RUN")
	if run == "" {
		t.Skip("set PLAYER_SYNC_TEST_WINLAB_MANAGER_RUN to the Mod Manager rehearsal output")
	}
	if !strings.HasPrefix(filepath.Base(run), winLabIsolatedPrefix+"manager-") {
		t.Fatal("Expected a private Mod Manager rehearsal directory.")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	requireWinLabGameClosed(t, ctx)
	dir, err := openVortexAbsoluteDirectory(run)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	var saved winLabModManagerRun
	raw, present, err := readF7File(dir, "manager-run.json", 64<<10)
	if err != nil || !present || json.Unmarshal(raw, &saved) != nil || saved.Version != DesktopVersion ||
		saved.InitialCheck != "false" || !insideWinLabDirectory(run, saved.ProfileRoot) {
		t.Fatal("Could not verify the private preparation record.")
	}
	client := newWinLabModManagerClient(t, ctx, filepath.Join(run, "state"), saved.SourceRoot, false)
	_, staged := client.profile(t, ctx)
	if !sameSteamFolder(staged.Root, saved.ProfileRoot, "windows") {
		t.Fatal("The reopened Mod Manager did not use the profile launched for F7 validation.")
	}
	view := client.get(t, ctx)
	row := winLabManagerSetting(t, view, "IntervalCheck")
	for _, expected := range []struct{ mod, key, category string }{
		{"ModConfMenu", "Hotkey", "binding"},
		{"PlanetCrafter Player Sync", "PreferInventoryStackingCraft", "guard"},
		{"Resource Scan", "ToggleScanningKey", "binding"},
	} {
		if !slices.ContainsFunc(view.Settings, func(setting managerSetting) bool {
			return setting.Mod == expected.mod && setting.Key == expected.key && setting.Category == expected.category && !setting.ReadOnly
		}) {
			t.Fatalf("No editable %s setting found for %s in %s", expected.category, expected.key, expected.mod)
		}
	}
	t.Logf("Reopened %d packages and %d settings, including F7, scan shortcut and crafting guard.", len(view.Packages), len(view.Settings))
	if !strings.EqualFold(row.Value, "true") {
		t.Fatal("AutoMine IntervalCheck did not change from false to true after the operator's F7 edit.")
	}
	writeWinLabJSON(t, run, "f7-readback.json", map[string]string{"setting": "IntervalCheck", "before": "false", "after": "true"})
	t.Log("The reloaded Mod Manager read the F7 AutoMine IntervalCheck edit from false to true after the game closed.")
}
