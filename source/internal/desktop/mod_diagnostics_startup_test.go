package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const startupModTestHeader = "[Message:   BepInEx] BepInEx 5.4.23.5 - Planet Crafter (12/09/2026 06:37:38)\n"
const startupModTestError = "[Error  :  AutoMine] local token=synthetic-placeholder\n"
const startupModTestFatal = "[Fatal  :  user@example.test] /home/private/game-path\n"
const startupModTestBridgeFail = "[Error  :   BepInEx] Error loading [PlanetCrafter Player Sync 1.1.1] : missing assembly\n"

func startupModTestLog(lines ...string) string {
	return startupModTestHeader + startupModChainStart + "\n" + strings.Join(lines, "")
}

func TestStartupModDiagnosticsParser(t *testing.T) {
	report, done, err := parseStartupModLog([]byte(startupModTestLog(
		startupModTestError, startupModTestFatal, startupModBridgeReady+"\r\n",
		"[Error  : Storage Customization] handled by the in-game listener\n")), false)
	if err != nil || !done || report == nil || len(report.Sources) != 2 || report.Unknown != 1 {
		t.Fatalf("did not parse complete startup evidence: done=%t err=%v", done, err)
	}
	body, err := report.attachment(false)
	if err != nil || !strings.Contains(body, `"source":"AutoMine"`) || !strings.Contains(body, `"source":"Other"`) ||
		strings.Contains(body, "synthetic-placeholder") || strings.Contains(body, "/home/") ||
		strings.Contains(body, "example.test") || strings.Contains(body, "Storage Customization") {
		t.Fatal("startup report did not retain just fixed names and counts before listener readiness")
	}
	for _, tc := range []struct {
		name, log  string
		full       bool
		done, send bool
		invalid    bool
	}{
		{name: "marker alone", log: startupModTestLog(startupModBridgeReady + "\n"), done: true},
		{name: "old bridge without marker", log: startupModTestLog(startupModTestError, startupModChainDone+"\n"), done: true},
		{name: "explicit bridge failure", log: startupModTestLog(startupModTestBridgeFail, startupModChainDone+"\n"), done: true, send: true},
		{name: "bridge dependency missing", log: startupModTestLog("[Error  :   BepInEx] Could not load [PlanetCrafter Player Sync 1.1.1] because it has missing dependencies: example\n", startupModChainDone+"\n"), done: true, send: true},
		{name: "failure still loading", log: startupModTestLog(startupModTestBridgeFail)},
		{name: "partial readiness marker", log: startupModTestLog(startupModTestError, startupModBridgeReady)},
		{name: "partial chain completion", log: startupModTestLog(startupModTestBridgeFail, startupModChainDone)},
		{name: "similar log message", log: startupModTestLog("[Error  :  AutoMine] Error loading [PlanetCrafter Player Sync 1.1.1] : example\n", startupModChainDone+"\n"), done: true},
		{name: "missing startup", log: startupModTestError + startupModBridgeReady + "\n", done: true, invalid: true},
		{name: "unknown stage", log: startupModTestHeader + startupModBridgeReady + "\n", done: true, invalid: true},
		{name: "second startup", log: startupModTestLog(startupModTestError, startupModBridgeReady+"\n", startupModTestHeader), done: true, invalid: true},
		{name: "window exhausted", log: startupModTestLog(startupModTestError), full: true, done: true, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, done, err := parseStartupModLog([]byte(tc.log), tc.full)
			if (err != nil) != tc.invalid || done != tc.done || (got != nil) != tc.send {
				t.Fatalf("unexpected result: report=%t done=%t err=%v", got != nil, done, err)
			}
		})
	}
}

func TestStartupModDiagnosticsVerboseLoaderAndDependency(t *testing.T) {
	// A real WinLab launch needed more than 164,000 bytes to reach the listener.
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
	at := time.Now()
	b := takeStartupModBaseline(t.Context(), startupModScope{root: root.Name()}, at)
	if !b.known || !b.consent {
		t.Fatal("no consented baseline")
	}
	fresh := startupModTestLog(strings.Repeat("[Debug  :  HarmonyX] local-only-private-asset\r\n", 5600),
		"[Error  :   BepInEx] Could not load [Guest Inventory Guard 1.0.0] because it has missing dependencies: fixture-private-dependency\r\n",
		"[Error  :   BepInEx] Could not load [fixture-private-mod 1.0.0] because it has missing dependencies: fixture-private-data\r\n",
		startupModBridgeReady+"\r\n", startupModTestError)
	fileInF7Fixture(t, root, startupModLogPath, fresh)
	file := filepath.Join(root.Name(), startupModLogPath)
	mtime := at.Add(time.Second)
	if err := os.Chtimes(file, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	data, full, err := b.read(t.Context(), at.Add(2*time.Second))
	if err != nil || full || len(data) != len(fresh) || len(data) <= 164784 {
		t.Fatal("verbose startup output was truncated before the readiness marker")
	}
	report, done, err := parseStartupModLog(data, full)
	if err != nil || !done || report == nil || len(report.Sources) != 2 {
		t.Fatalf("invalid verbose startup capture: done=%t err=%v", done, err)
	}
	wire, err := report.attachment(false)
	if err != nil || !strings.Contains(wire, `"source":"Guest Inventory Guard"`) || !strings.Contains(wire, `"source":"BepInEx"`) ||
		strings.Contains(wire, "private") || strings.Contains(wire, "AutoMine") || strings.Contains(wire, "HarmonyX") {
		t.Fatal("the report lost its known mod name or leaked preloader details")
	}
	if _, done, err := parseStartupModLog([]byte(startupModTestLog(strings.Repeat("\n", startupModLogWindow))), true); !done || !errors.Is(err, errStartupModWindow) {
		t.Fatal("a bounded but incomplete prefix needs its own ledger outcome")
	}
}

func TestStartupModDiagnosticsFreshLogWindows(t *testing.T) {
	for _, mode := range []string{"append", "truncate", "new file", "replace log", "replace profile", "stale", "partial old line", "future timestamp"} {
		t.Run(mode, func(t *testing.T) {
			root := temporaryRoot(t)
			scope := startupModScope{root: root.Name(), profile: root.Name(), server: defaultService}
			fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
			file := filepath.Join(root.Name(), startupModLogPath)
			at := time.Now().Add(-4 * time.Second)
			old := startupModTestLog(strings.Repeat("[Error  :  AutoMine] previous launch\n", 99))
			if mode == "partial old line" {
				old = strings.TrimSuffix(old, "\n")
			}
			if mode != "new file" && mode != "replace profile" {
				fileInF7Fixture(t, root, startupModLogPath, old)
				if err := os.Chtimes(file, at.Add(-time.Second), at.Add(-time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			b := takeStartupModBaseline(t.Context(), scope, at)
			if !b.known || !b.consent {
				t.Fatal("could not inspect the closed-game log baseline")
			}
			fresh := startupModTestLog(startupModTestError, startupModBridgeReady+"\n")
			switch mode {
			case "append", "partial old line":
				fresh = old + fresh
			case "replace log":
				if err := os.Rename(file, file+".fixture-previous"); err != nil {
					t.Fatal(err)
				}
			case "replace profile":
				// Supply the path of a different ordinary directory as if
				// the deployment path had been replaced since baseline.
				root = temporaryRoot(t)
				b.scope.root = root.Name()
				file = filepath.Join(root.Name(), startupModLogPath)
			case "stale":
				fresh = old
			}
			fileInF7Fixture(t, root, startupModLogPath, fresh)
			mtime := at.Add(time.Second)
			if mode == "future timestamp" {
				mtime = at.Add(time.Hour)
			}
			if err := os.Chtimes(file, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			contents, full, err := b.read(t.Context(), at.Add(2*time.Second))
			switch mode {
			case "replace log", "replace profile", "partial old line", "future timestamp":
				if !errors.Is(err, errStartupModLog) {
					t.Fatalf("expected ambiguous log rejection, got %v", err)
				}
			case "stale":
				if err != nil || len(contents) != 0 {
					t.Fatalf("stale bytes reached the startup parser, error %v", err)
				}
			default:
				if err != nil || full || string(contents) != startupModTestLog(startupModTestError, startupModBridgeReady+"\n") {
					t.Fatalf("incorrect fresh log span, full=%t err=%v", full, err)
				}
			}
		})
	}
}

func TestStartupModDiagnosticsLaunchAndReceipt(t *testing.T) {
	for _, kind := range []string{"acknowledged", "prepared launch", "missing receipt", "late consent", "revoked", "no observed close", "changed scope", "wrong service"} {
		t.Run(kind, func(t *testing.T) {
			received := make(chan map[string]string, 2)
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fields := make(map[string]string)
				if r.URL.Path != "/api/reports" || !bindingSessionID.MatchString(r.Header.Get("Idempotency-Key")) ||
					json.NewDecoder(r.Body).Decode(&fields) != nil {
					http.Error(w, "invalid startup report", http.StatusBadRequest)
					return
				}
				received <- fields
				receipt := "startup-report-receipt"
				if kind == "missing receipt" {
					receipt = ""
				}
				writeJSON(w, http.StatusCreated, result{ID: receipt})
			}))
			defer service.Close()
			root := temporaryRoot(t)
			a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Server: service.URL, Address: "127.0.0.1:48120"})
			if err != nil {
				t.Fatal(err)
			}
			if kind != "wrong service" {
				a.allowGameSend = func(address string) bool { return address == service.URL }
			}
			if kind == "prepared launch" {
				root = temporaryRoot(t)
				a.runtimeRoot = root.Name()
			}
			a.checkGame = func(context.Context) (bool, error) { return true, nil }
			if kind != "late consent" {
				fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
			}
			at := time.Now().Add(-3 * time.Second)
			scope := a.startupModScopeLocked()
			a.gameOpen = false
			if kind == "prepared launch" {
				a.armPreparedStartupModDiagnostics(t.Context(), root.Name())
				at = a.startupMod.baseline.at
			} else if kind != "no observed close" {
				a.observeStartupModDiagnostics(t.Context(), scope, false, nil, at)
			}
			if kind == "revoked" {
				fileInF7Fixture(t, root, localReportingConfig,
					strings.Replace(testModDiagnosticsConsent, "ShareModDiagnostics = true", "ShareModDiagnostics = false", 1))
			}
			if kind == "late consent" {
				fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
			}
			fileInF7Fixture(t, root, startupModLogPath, startupModTestLog(startupModTestError, startupModBridgeReady+"\n"))
			file := filepath.Join(root.Name(), startupModLogPath)
			mtime := at.Add(time.Second)
			if err := os.Chtimes(file, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			if kind == "changed scope" {
				other := temporaryRoot(t)
				a.runtimeRoot = other.Name()
				scope = a.startupModScopeLocked()
				fileInF7Fixture(t, other, localReportingConfig, testModDiagnosticsConsent)
			}
			a.gameOpen = true
			a.observeStartupModDiagnostics(t.Context(), scope, true, nil, at.Add(2*time.Second))
			wantAck := kind == "acknowledged" || kind == "prepared launch"
			wantQueued := wantAck || kind == "missing receipt"
			a.mu.Lock()
			queued := a.counters["Startup mod diagnostics queued"]
			a.mu.Unlock()
			if (queued == 1) != wantQueued {
				t.Fatalf("unexpected startup submission count %d", queued)
			}
			if !wantQueued {
				return
			}
			select {
			case fields := <-received:
				var report modDiagnosticsReport
				if fields["summary"] != startupModSummary || fields["mod"] != startupModReportName ||
					json.Unmarshal([]byte(fields["log"]), &report) != nil ||
					len(report.Sources) != 1 || report.Sources[0].Source != "AutoMine" || report.Sources[0].Error != 1 ||
					strings.Contains(fields["log"], "synthetic-placeholder") {
					t.Fatal("the service did not receive only the expected startup evidence")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the startup worker did not contact the isolated service")
			}
			a.observeStartupModDiagnostics(t.Context(), scope, true, nil, at.Add(3*time.Second))
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				a.mu.Lock()
				acked := a.counters["Startup mod diagnostics acknowledged"]
				failed := a.counters["Startup mod diagnostics sends failed"]
				sent := a.counters["Startup mod diagnostics queued"]
				active := a.startupMod.delivery != nil
				a.mu.Unlock()
				if !active {
					if sent != 1 || acked+failed != 1 || (acked == 1) != wantAck {
						t.Fatalf("unexpected startup result: queued=%d acknowledged=%d failed=%d", sent, acked, failed)
					}
					return
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatal("the startup worker did not record its delivery outcome")
		})
	}
}
