package desktop

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVortexUpgradePendingProtectsAnInterruptedDeployment(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		file   string
		expiry time.Time
		allow  bool
		schema int
	}{
		{name: "idle", allow: true},
		{name: "pending", file: vortexUpgradeRequestFile, expiry: now.Add(time.Second), schema: vortexUpgradeSchema},
		{name: "expired unclaimed", file: vortexUpgradeRequestFile, expiry: now.Add(-time.Hour), allow: true, schema: vortexUpgradeSchema},
		{name: "expired legacy unclaimed", file: vortexUpgradeRequestFile, expiry: now.Add(-time.Hour), allow: true, schema: 1},
		{name: "unknown unclaimed", file: vortexUpgradeRequestFile, expiry: now.Add(-time.Hour), schema: 3},
		{name: "expired claimed", file: vortexUpgradeClaimFile, expiry: now.Add(-time.Hour)},
		{name: "journal without claim", file: vortexUpgradeJournalFile, expiry: now.Add(-time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.file != "" {
				request := vortexUpgradeRequest{vortexHostRequest: vortexHostRequest{
					Schema: tc.schema, ID: "0102030405060708090a0b0c0d0e0f10", Expires: tc.expiry.UnixMilli(),
				}}
				data, err := json.Marshal(request)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, tc.file), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			got := vortexUpgradeIdle(root, now)
			if (got == nil) != tc.allow || !tc.allow && !errors.Is(got, errVortexUpgradeReview) {
				t.Fatalf("wanted allow=%v, got %v", tc.allow, got)
			}
			if tc.allow && tc.file != "" {
				if err := retireUnclaimedVortexUpgrade(root, now); err != nil {
					t.Fatal(err)
				}
				if _, err := root.Lstat(tc.file); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expired unclaimed request was preserved: %v", err)
				}
			}
		})
	}
}

func TestVortexUpgradeResultRequiresMatchingScopeAndReceipt(t *testing.T) {
	now := time.Now()
	request := vortexUpgradeRequest{
		vortexHostRequest: vortexHostRequest{
			Schema: vortexUpgradeSchema, ID: "0102030405060708090a0b0c0d0e0f10",
			Profile: "active", Expires: now.Add(vortexHostExpiry).UnixMilli(),
		},
		Manifest: vortexPrerequisiteLabManifest,
	}
	valid := vortexUpgradeResult{
		Schema: vortexUpgradeSchema, ID: request.ID, Status: "settled", UpdatedMS: now.UnixMilli(),
		Source: "PlayerSync-Prerequisites-" + request.ID, Profile: request.Profile, Manifest: request.Manifest,
	}
	if !validVortexUpgradeResult(request, valid, now) {
		t.Fatal("a matching receipt was rejected")
	}
	for _, change := range []func(*vortexUpgradeResult){
		func(result *vortexUpgradeResult) { result.Schema = 1 },
		func(result *vortexUpgradeResult) { result.ID = "other request" },
		func(result *vortexUpgradeResult) { result.UpdatedMS-- },
		func(result *vortexUpgradeResult) { result.Source = "earlier package" },
		func(result *vortexUpgradeResult) { result.Manifest = vortexPrerequisiteOldManifest },
		func(result *vortexUpgradeResult) { result.Profile = "different-active" },
		func(result *vortexUpgradeResult) { result.Status = "rolled-back" },
		func(result *vortexUpgradeResult) { result.UpdatedMS += time.Minute.Milliseconds() },
	} {
		invalid := valid
		change(&invalid)
		if validVortexUpgradeResult(request, invalid, now) {
			t.Fatalf("invalid result was accepted: %+v", invalid)
		}
	}
}

func TestVortexUpgradeStateDefersGameLaunch(t *testing.T) {
	app := &App{vortexUpgrade: vortexUpgradeJob{view: vortexUpgradeView{Phase: "pending"}}}
	if !app.initializationActiveLocked() {
		t.Fatal("a pending update did not reserve the installation")
	}
	if err := app.gameLaunchBlockedLocked(steamLaunchBaseline{}, time.Now()); err == nil {
		t.Fatal("a pending update did not defer launch")
	}
}

func TestVortexFinishReceiptOnlyAcceptsTheCorrespondingSettledPackage(t *testing.T) {
	now := time.Now()
	const id = "0102030405060708090a0b0c0d0e0f10"
	const source = "PlayerSync-Prerequisites-" + id
	const profile = "active-vortex"
	for _, build := range []struct {
		name string
		sha  string
	}{
		{"1.1.1", vortexPrerequisiteOldBridgeSHA},
		{"1.1.5", vortexPrerequisite115BridgeSHA},
		{"1.1.6 lab", vortexPrerequisiteLabBridgeSHA},
		{"1.1.6 RC5", vortexPrerequisiteRC5BridgeSHA},
		{"1.1.6 RC7", vortexPrerequisiteRC7BridgeSHA},
		{"1.1.6 RC11", vortexPrerequisiteRC11BridgeSHA},
		{"1.1.6 native invite", vortexPrerequisiteNativeBridgeSHA},
	} {
		prior, _ := knownVortexPrerequisiteSource(build.sha)
		t.Run(build.name, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				change func(*vortexUpgradeResult)
			}{
				{name: "matching settled"},
				{name: "no retained receipt"},
				{name: "legacy schema", change: func(result *vortexUpgradeResult) { result.Schema = 1 }},
				{name: "another operation", change: func(result *vortexUpgradeResult) { result.ID = "other" }},
				{name: "matching incomplete", change: func(result *vortexUpgradeResult) { result.Status = "accepted" }},
				{name: "another profile", change: func(result *vortexUpgradeResult) { result.Profile = "different" }},
				{name: "wrong source", change: func(result *vortexUpgradeResult) { result.Source = "older package" }},
				{name: "wrong manifest", change: func(result *vortexUpgradeResult) { result.Manifest = vortexPrerequisiteNewManifest }},
				{name: "different verified source", change: func(result *vortexUpgradeResult) {
					result.Manifest = vortexPrerequisiteRC7Manifest
					if result.Manifest == prior.manifest {
						result.Manifest = vortexPrerequisiteOldManifest
					}
				}},
				{name: "future timestamp", change: func(result *vortexUpgradeResult) { result.UpdatedMS = now.Add(time.Minute).UnixMilli() }},
			} {
				t.Run(tc.name, func(t *testing.T) {
					root := temporaryRoot(t)
					writeVortexTestJSON(t, filepath.Join(root.Name(), vortexUpgradeResultFile), vortexUpgradeResult{
						Schema: vortexUpgradeSchema, ID: "other", Status: "failed",
					})
					if tc.name != "no retained receipt" {
						result := vortexUpgradeResult{
							Schema: vortexUpgradeSchema, ID: id, Status: "settled", Source: source,
							UpdatedMS: now.Add(-time.Hour).UnixMilli(), Manifest: prior.manifest, Profile: profile,
						}
						if tc.change != nil {
							tc.change(&result)
						}
						writeVortexTestJSON(t, filepath.Join(root.Name(), vortexUpgradeReceiptBase+id+".json"), result)
					}
					want := tc.name == "matching settled"
					if err := vortexFinishReceipt(root, source, profile, prior, now); (err == nil) != want {
						t.Fatalf("wanted accept=%v, got %v", want, err)
					}
					if err := vortexFinishReceipt(root, "PlayerSync-Prerequisites-redirected", profile, prior, now); err == nil {
						t.Fatal("a source outside the supported nonce format was accepted")
					}
				})
			}
		})
	}
}

func TestVortexUpgradeRequiresFreshSupportForProductionManifest(t *testing.T) {
	now := time.Now()
	process := vortexBootstrapProcess{pid: 7, started: now.Add(-time.Second)}
	for _, tc := range []struct {
		name     string
		schema   int
		manifest string
		age      time.Duration
		want     bool
	}{
		{"current", vortexUpgradeSchema, vortexPrerequisiteNewManifest, 0, true},
		{"previous extension", 1, "", 0, false},
		{"lab manifest", vortexUpgradeSchema, vortexPrerequisiteLabManifest, 0, false},
		{"RC5 manifest", vortexUpgradeSchema, vortexPrerequisiteRC5Manifest, 0, false},
		{"RC7 manifest", vortexUpgradeSchema, vortexPrerequisiteRC7Manifest, 0, false},
		{"RC11 manifest", vortexUpgradeSchema, vortexPrerequisiteRC11Manifest, 0, false},
		{"prior native invite manifest", vortexUpgradeSchema, vortexPrerequisiteNativeManifest, 0, false},
		{"earlier process", vortexUpgradeSchema, vortexPrerequisiteNewManifest, -2 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := temporaryRoot(t)
			writeVortexTestJSON(t, filepath.Join(root.Name(), vortexUpgradeSupportFile), vortexUpgradeSupport{
				vortexBootstrapSupport: vortexBootstrapSupport{Schema: tc.schema, UpdatedMS: now.Add(tc.age).UnixMilli()},
				Manifest:               tc.manifest,
			})
			if got := vortexUpgradeCapability(root, process, now); got != tc.want {
				t.Fatalf("upgrade capability = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVortexFinishTakesPrecedenceOverInstalledBridge(t *testing.T) {
	bundle := setupBundle{Version: "1.1.6", DLLSHA: vortexPrerequisiteNewBridgeSHA}
	view := setupView{
		setupInspection:  setupInspection{Root: "root", Manager: "vortex"},
		InstalledMatches: true,
		Action:           "finish-vortex",
		Reason:           "Finish the profile update.",
	}
	update := planBridgeUpdate(view, bundle, "closed", nil)
	if update.Status != "vortex-update" || update.Message != view.Reason {
		t.Fatalf("installed bridge hid the profile update: %+v", update)
	}
	view.Action, view.vortexReview = "", true
	update = planBridgeUpdate(view, bundle, "closed", nil)
	if update.Status != "vortex-review" {
		t.Fatalf("installed bridge hid the deployment review: %+v", update)
	}
}
