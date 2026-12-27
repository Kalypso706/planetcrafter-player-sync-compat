package desktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

// Use the compiled C# channel against the actual desktop handlers, with no
// listeners or installed game. The pipe carries only a synthetic local kit.
func TestRepairChannelBridgeRoundTrip(t *testing.T) {
	runBridgeRoundTrip(t, false)
}

func TestSignedRecipeBridgeRoundTrip(t *testing.T) {
	runBridgeRoundTrip(t, true)
}

func runBridgeRoundTrip(t *testing.T, recipes bool) {
	t.Helper()
	dll := os.Getenv("PLAYER_SYNC_TEST_REPAIR_CHANNEL_DLL")
	if dll == "" {
		t.Skip("set PLAYER_SYNC_TEST_REPAIR_CHANNEL_DLL to the built RepairChannelTests.dll")
	}
	role, mode, expected := "solo", "--test-repair-channel-round-trip", 1
	if recipes {
		role, mode, expected = "guest", "--desktop-recipe", 2
	}
	a, receipt, _ := repairChannelFixture(t, role)
	var recipeStep func(string, string) string
	if recipes {
		receipt.Kit = []liverepair.Build{{
			GUID: "sangbigye.planetcrafter.hudmetrics", Version: "1.1.0",
			SHA256: "3ad96d4f9a35e6491c0757eb987e785c2dad2c87093154ef4a29386c01b0c5e7",
		}}
		receipt.Decisions = []liverepair.Decision{}
		a.liveRepairs.current = receipt
		recipeStep = newRecipeRoundTrip(t, a)
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "dotnet", dll, mode)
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
	if _, err := fmt.Fprintln(input, string(encoded)); err != nil {
		t.Fatal(err)
	}
	handler := a.Handler()
	call := func(method, route, csrf string, data []byte, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+a.address+route, bytes.NewReader(data))
		req.Header.Set("Origin", "http://"+a.address)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s returned %d instead of %d", route, w.Code, want)
		}
		return bytes.TrimSpace(w.Body.Bytes())
	}
	scanner := bufio.NewScanner(output)
	var queued repairCommandStatus
	done := false
	for scanner.Scan() {
		var frame struct {
			Path, Payload, CSRF string
			Done                bool
			Activations         []int
			Reverted            bool
		}
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			t.Fatal("invalid bridge transport frame")
		}
		if frame.Done {
			if recipes && (!frame.Reverted || len(frame.Activations) != 2 ||
				frame.Activations[0] != 1 || frame.Activations[1] != 2) {
				t.Fatal("expected two different recipe activations and local undo in one bridge process")
			}
			done = true
			break
		}
		var reply []byte
		switch frame.Path {
		case "/api/game-repairs/session":
			reply = call(http.MethodGet, frame.Path, "", nil, http.StatusOK)
		case "/api/game-repairs/poll":
			reply = call(http.MethodPost, frame.Path, frame.CSRF, []byte(frame.Payload), http.StatusOK)
			if recipes {
				queued.ID = recipeStep(frame.Payload, queued.ID)
			} else if queued.ID == "" {
				f := liveRepairOperationForm{
					Operation: "withdraw", RepairID: "architect-ghost", Revision: 1, Consent: true,
					ReceiptSequence: receipt.Sequence, Generation: receipt.Generation, CatalogSHA256: receipt.CatalogSHA256,
					ControlID: a.repairChannelControlIDLocked(),
				}
				data, err := json.Marshal(f)
				if err != nil {
					t.Fatal(err)
				}
				if json.Unmarshal(call(http.MethodPost, "/api/live-repairs/operation", a.csrf, data, http.StatusAccepted), &queued) != nil ||
					queued.ID == "" {
					t.Fatal("failed to queue live repair for the compiled bridge")
				}
			}
		default:
			t.Fatal("the compiled bridge used an unrelated route")
		}
		if _, err := fmt.Fprintln(input, string(reply)); err != nil {
			t.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	_ = input.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("compiled bridge exited with %v, stderr length %d", err, diagnostic.Len())
	}
	status, ok := a.repairCommandStatus(queued.ID)
	if !done || !ok || status.State != "applied" || a.counters["Repair channel grants issued"] != uint64(expected) ||
		a.counters["Repair channel commands applied"] != uint64(expected) {
		t.Fatalf("compiled bridge did not yield one granted and applied operation: state=%s", status.State)
	}
}
