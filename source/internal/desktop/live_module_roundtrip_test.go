package desktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
	"planetcrafter-player-sync/internal/liverepair"
)

type moduleLabPackage struct {
	build    liverepair.Build
	revision liveModuleActive
	manifest []byte
	dll      []byte
}

func readModuleLabPackage(t *testing.T, dir, id string, revision int) moduleLabPackage {
	t.Helper()
	name := filepath.Join(dir, fmt.Sprintf("%s-%d", id, revision))
	envelope, err := os.ReadFile(name + ".manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := livemodule.Verify(envelope, time.Now())
	if err != nil {
		t.Fatalf("signed test package %s revision %d: %v", id, revision, err)
	}
	if pkg.ID != id || pkg.Revision != revision {
		t.Fatal("unexpected test package identity")
	}
	p := moduleLabPackage{
		build:    liverepair.Build{GUID: pkg.Target, Version: pkg.Version, SHA256: pkg.SHA256},
		revision: liveModuleActive{ID: id, Revision: revision, Digest: livemodule.Digest(pkg), Target: pkg.Target},
		manifest: envelope,
	}
	if !pkg.Revoked {
		p.dll, err = os.ReadFile(name + ".dll")
		if err != nil {
			t.Fatal(err)
		}
	}
	return p
}

type moduleLabClient struct {
	t *testing.T
	a *App
	h http.Handler
}

func (c moduleLabClient) send(method, path, contentType, csrf string, body []byte) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest(method, "http://"+c.a.address+path, bytes.NewReader(body))
	req.Header.Set("Origin", "http://"+c.a.address)
	req.Header.Set("X-CSRF-Token", csrf)
	req.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, req)
	return w
}

func (c moduleLabClient) importPackage(p moduleLabPackage, want int) {
	c.t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	add := func(field, name string, data []byte) {
		c.t.Helper()
		part, err := writer.CreateFormFile(field, name)
		if err == nil {
			_, err = part.Write(data)
		}
		if err != nil {
			c.t.Fatal(err)
		}
	}
	add("manifest", "repair.json", p.manifest)
	if p.dll != nil {
		add("module", "repair.dll", p.dll)
	}
	if err := writer.Close(); err != nil {
		c.t.Fatal(err)
	}
	w := c.send(http.MethodPost, "/api/live-modules/import", writer.FormDataContentType(), c.a.csrf, body.Bytes())
	if w.Code != want {
		c.t.Fatalf("import %s r%d returned %d, expected %d: %s",
			p.revision.ID, p.revision.Revision, w.Code, want, w.Body)
	}
}

func (c moduleLabClient) view() liveModuleView {
	c.t.Helper()
	w := c.send(http.MethodGet, "/api/live-modules", "", "", nil)
	var view liveModuleView
	if err := json.Unmarshal(w.Body.Bytes(), &view); w.Code != http.StatusOK || err != nil {
		c.t.Fatalf("invalid live modules view: HTTP %d, %v", w.Code, err)
	}
	return view
}

func (c moduleLabClient) activate(p liveModuleActive) string {
	c.t.Helper()
	view := c.view()
	if view.ControlID == "" || !slices.ContainsFunc(view.Modules, func(row liveModuleRowView) bool {
		return row.ID == p.ID && row.Revision == p.Revision && row.Digest == p.Digest && row.CanActivate
	}) {
		c.t.Fatalf("verified module %s r%d cannot be reviewed: %+v", p.ID, p.Revision, view)
	}
	body, err := json.Marshal(map[string]any{
		"id": p.ID, "revision": p.Revision, "digest": p.Digest,
		"operation": "activate", "controlId": view.ControlID, "consent": true,
	})
	if err != nil {
		c.t.Fatal(err)
	}
	w := c.send(http.MethodPost, "/api/live-modules/operation", "application/json", c.a.csrf, body)
	var status repairCommandStatus
	if err := json.Unmarshal(w.Body.Bytes(), &status); w.Code != http.StatusAccepted || err != nil || status.ID == "" {
		c.t.Fatalf("module activation request returned %d, %v: %s", w.Code, err, w.Body)
	}
	return status.ID
}

// The same game process performs all three approved grants, then restores
// each target independently. Routes are real app handlers with no listeners.
func TestSignedModuleBridgeRoundTrip(t *testing.T) {
	dir, dll := os.Getenv("PLAYER_SYNC_TEST_MODULE_FIXTURE"), os.Getenv("PLAYER_SYNC_TEST_REPAIR_CHANNEL_DLL")
	if dir == "" || dll == "" {
		t.Skip("run tests/live_module_bridge.py for signed synthetic DLLs and the compiled game channel")
	}
	storageOne := readModuleLabPackage(t, dir, "demo-storage", 1)
	automationOne := readModuleLabPackage(t, dir, "demo-automation", 1)
	storageTwo := readModuleLabPackage(t, dir, "demo-storage", 2)
	automationRevoke := readModuleLabPackage(t, dir, "demo-automation", 2)
	if storageOne.build == automationOne.build || storageOne.build != storageTwo.build ||
		automationOne.build != automationRevoke.build {
		t.Fatal("test modules must exercise two distinct mod targets and a replacement")
	}
	a, receipt, _ := repairChannelFixture(t, "guest")
	receipt.Kit = []liverepair.Build{storageOne.build, automationOne.build}
	receipt.Decisions = []liverepair.Decision{}
	a.liveRepairs.current = receipt
	c := moduleLabClient{t, a, a.Handler()}
	tampered := storageOne
	tampered.dll = slices.Clone(storageOne.dll)
	tampered.dll[len(tampered.dll)-1] ^= 1
	c.importPackage(tampered, http.StatusBadRequest)
	c.importPackage(storageOne, http.StatusOK)
	c.importPackage(automationOne, http.StatusOK)

	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "dotnet", dll, "--desktop-module")
	cmd.Env = append(os.Environ(), "PLAYER_SYNC_TEST_MODULE_ROOT="+a.liveRepairs.root)
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = input.Close()
		cancel()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	}()
	respond := func(body []byte) {
		t.Helper()
		if _, err := fmt.Fprintln(input, string(body)); err != nil {
			t.Fatal(err)
		}
	}
	respond(encoded)
	stages := []struct {
		pkg    moduleLabPackage
		active []liveModuleActive
	}{
		{storageOne, []liveModuleActive{storageOne.revision}},
		{automationOne, []liveModuleActive{storageOne.revision, automationOne.revision}},
		{storageTwo, []liveModuleActive{storageTwo.revision, automationOne.revision}},
	}
	sequence := []liveModuleActive{storageOne.revision, automationOne.revision, storageTwo.revision}
	hasActive := func(got, want []liveModuleActive) bool {
		if len(got) != len(want) {
			return false
		}
		for _, item := range want {
			if !slices.Contains(got, item) {
				return false
			}
		}
		return true
	}
	var queued string
	var completed int
	var revocationImported, revocationDelivered, clean, done bool
	scanner := bufio.NewScanner(output)
	for scanner.Scan() {
		var frame struct {
			Path        string             `json:"path"`
			Payload     string             `json:"payload"`
			CSRF        string             `json:"csrf"`
			Done        bool               `json:"done"`
			Activations []liveModuleActive `json:"activations"`
			Reverted    bool               `json:"reverted"`
			Revoked     bool               `json:"revoked"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Done {
			if !frame.Reverted || !frame.Revoked || !slices.Equal(frame.Activations, sequence) {
				t.Fatal("fixture did not verify both repairs, replacement, Undo and revocation")
			}
			done = true
			break
		}
		var method string
		switch frame.Path {
		case "/api/game-repairs/session":
			method = http.MethodGet
		case "/api/game-repairs/poll":
			method = http.MethodPost
		default:
			t.Fatalf("unexpected game request: %q", frame.Path)
		}
		w := c.send(method, frame.Path, "application/json", frame.CSRF, []byte(frame.Payload))
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", frame.Path, w.Code, w.Body)
		}
		if method == http.MethodPost {
			var poll repairPollForm
			var reply repairPollReply
			if json.Unmarshal([]byte(frame.Payload), &poll) != nil || poll.ModuleVersion != liveModuleVersion ||
				json.Unmarshal(w.Body.Bytes(), &reply) != nil {
				t.Fatal("fixture did not negotiate live module support")
			}
			for _, revoked := range reply.RevokeModules {
				if revoked.ID == automationRevoke.revision.ID && revoked.Revision == automationRevoke.revision.Revision {
					revocationDelivered = true
				}
			}
			if queued != "" {
				status, ok := a.repairCommandStatus(queued)
				if !ok {
					t.Fatal("operation disappeared")
				}
				switch status.State {
				case "applied":
					if !hasActive(poll.ActiveModules, stages[completed].active) {
						t.Fatalf("unexpected active modules after approval %d: %+v", completed+1, poll.ActiveModules)
					}
					queued = ""
					completed++
					if completed == 2 {
						c.importPackage(storageTwo, http.StatusOK)
					}
				case "blocked", "revoked", "expired", "rejected":
					t.Fatalf("expected the reviewed module to activate, got %q", status.State)
				}
			}
			switch {
			case queued == "" && completed < len(stages):
				queued = c.activate(stages[completed].pkg.revision)
			case completed == len(stages) && !revocationImported && hasActive(poll.ActiveModules, []liveModuleActive{automationOne.revision}):
				c.importPackage(automationRevoke, http.StatusOK)
				revocationImported = true
			case revocationDelivered && len(poll.ActiveModules) == 0:
				clean = true
			}
		}
		respond(bytes.TrimSpace(w.Body.Bytes()))
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	_ = input.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("compiled module fixture exited with %v: %s", err, diagnostic.String())
	}
	if !done || !revocationImported || !revocationDelivered || !clean ||
		completed != len(stages) || a.counters["Repair channel grants issued"] != 3 ||
		a.counters["Repair channel commands applied"] != 3 {
		t.Fatalf("desktop did not observe all lifecycle stages: completed=%d revoked=%v clean=%v",
			completed, revocationDelivered, clean)
	}
}

func TestSignedModuleRejectsRemoteActivation(t *testing.T) {
	dir := os.Getenv("PLAYER_SYNC_TEST_MODULE_FIXTURE")
	if dir == "" {
		t.Skip("run tests/live_module_bridge.py for a signed synthetic package")
	}
	p := readModuleLabPackage(t, dir, "demo-storage", 1)
	a, r, now := repairChannelFixture(t, "host")
	r.Kit = append(slices.Clone(r.Kit), p.build)
	a.liveRepairs.current = r
	c := moduleLabClient{t, a, a.Handler()}
	c.importPackage(p, http.StatusOK)
	f := repairPollFixture(r, 1)
	f.ModuleVersion = liveModuleVersion
	if _, ok := a.pollRepairChannelLocked(now, f); !ok {
		t.Fatal("verified host could not enter the channel")
	}
	if _, ok := a.captureRepairHostProofLocked(now, r, a.liveRepairs.root); !ok {
		t.Fatal("remote denial test lacks a verified host")
	}
	if id, err := a.queueRemoteRepairCommand(r, "activate", p.revision.ID, p.revision.Revision, now.Add(time.Minute)); err == nil || id != "" {
		t.Fatal("remote support queued an executable repair")
	}
	if c.activate(p.revision) == "" {
		t.Fatal("the same module must be eligible for local review")
	}
}
