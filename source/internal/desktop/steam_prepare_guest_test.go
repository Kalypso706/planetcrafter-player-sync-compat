package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type nativeGuestFixtureTransport struct {
	preflightTransport
	offer     []byte
	files     map[string][]byte
	fetching  chan struct{}
	finish    chan struct{}
}

func (f *nativeGuestFixtureTransport) Review(ctx context.Context, _ string) ([]byte, time.Time, error) {
	return f.offer, time.Now().Add(time.Minute), ctx.Err()
}

func (f *nativeGuestFixtureTransport) Fetch(ctx context.Context, _ string, wanted []string) (map[string][]byte, error) {
	close(f.fetching)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-f.finish:
	}
	out := make(map[string][]byte, len(wanted))
	for _, hash := range wanted {
		out[hash] = f.files[hash]
	}
	return out, nil
}

func nativeGuestFixture(t *testing.T, target string, requiresShare bool) (*App, *os.Root, *nativeGuestFixtureTransport) {
	t.Helper()
	host, hostRoot := newGuestSessionFixture(t, "host")
	guest, guestRoot := newGuestSessionFixture(t, "guest")
	menu, err := hostRoot.ReadFile("plugins/ModConfMenu/ModConfMenu.dll")
	if err != nil {
		t.Fatal(err)
	}
	fileInF7Fixture(t, guestRoot, "plugins/ModConfMenu/ModConfMenu.dll", string(menu))
	library, _, err := loadPackLibrary(host.dir)
	if err != nil {
		t.Fatal(err)
	}
	manifest, files, err := host.snapshotHostSession(t.Context(), hostRoot.Name(), "manual", library.Profiles[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	var hashes []string
	for hash := range preflightPrivateFiles(manifest, files, nil) {
		hashes = append(hashes, hash)
	}
	slices.Sort(hashes)
	offer, err := json.Marshal(preflightOffer{
		Version: preflightOfferVersion, Manifest: manifest, Private: hashes,
		Connect: target, RequiresShare: requiresShare,
	})
	if err != nil {
		t.Fatal(err)
	}
	service := &nativeGuestFixtureTransport{
		offer: offer, files: files, fetching: make(chan struct{}), finish: make(chan struct{}),
	}
	guest.preparationClient = service
	return guest, guestRoot, service
}

func TestNativeGuestReleasesOnlyAfterHostFilesAreStaged(t *testing.T) {
	if !supportedSteamLaunchPlatform(runtime.GOOS) || runtime.GOARCH != "amd64" {
		t.Skip("requires a supported Steam launch platform")
	}
	guest, original, service := nativeGuestFixture(t, steamTestConnect, false)
	var starts atomic.Int32
	guest.startLaunch = func(modpackLaunchCommand, func(error)) error {
		starts.Add(1)
		return nil
	}
	observeGuestPlayGame(t, guest)
	if !guest.deferForSteamLaunch() {
		t.Fatal("fixture did not observe the invitation already accepted in Steam")
	}
	responses, cancel, err := guest.startNativeGuest(steamTestConnect, "fixture link")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	select {
	case <-service.fetching:
	case <-time.After(8 * time.Second):
		t.Fatal("host file acquisition did not start")
	}
	select {
	case <-responses:
		t.Fatal("Steam was released before the host’s files arrived")
	default:
	}
	guest.mu.Lock()
	blocked := guest.gameLaunchBlockedLocked(steamLaunchBaseline{}, time.Now())
	guest.mu.Unlock()
	if blocked != errGameLaunchPending {
		t.Fatal("another desktop launch could bypass the accepted Steam invitation")
	}
	close(service.finish)

	var released nativeGuestRelease
	select {
	case released = <-responses:
		if released.Err != nil {
			t.Fatal(released.Err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Steam did not receive its prepared BepInEx path")
	}
	guest.mu.Lock()
	root, reservation := guest.runtimeRoot, guest.gameLaunch
	s := guest.guestSession
	generation := s.view.Generation
	stageLaunched := s.stage.launched
	guest.mu.Unlock()
	assembly := filepath.Join(root, "core", "BepInEx.Preloader.dll")
	if root == "" || root == original.Name() || reservation == nil || reservation.runtimeRoot != root ||
		!stageLaunched || released.Generation != generation || !bindingSessionID.MatchString(released.Generation) ||
		released.Assembly != steamDoorstopAssembly(assembly, runtime.GOOS) || starts.Load() != 0 {
		t.Fatal("Steam did not receive exclusive ownership of the prepared profile")
	}
	if _, err := os.Stat(assembly); err != nil {
		t.Fatal("the prepared loader was missing at handoff")
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(sessionHostDir+"Example.dll")))
	if err != nil || !slices.Equal(data, append(localArchiveTestDLL(), byte(7))) {
		t.Fatal("the host’s plugin was missing or different at handoff")
	}
	if _, ok := <-responses; ok {
		t.Fatal("the preparation released Steam more than once")
	}
}

func TestNativeGuestRejectsUnmatchedTargetOrSharing(t *testing.T) {
	for _, test := range []struct {
		name, target, reason string
		requireShare        bool
	}{
		{"different world", steamTestConnect[:len(steamTestConnect)-1] + "8", "different Steam invitation", false},
		{"guest sharing off", steamTestConnect, "requires inventory sharing", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			guest, root, service := nativeGuestFixture(t, test.target, test.requireShare)
			fileInF7Fixture(t, root, guestPolicyName, "[Multiplayer]\nShareManifestWithHost = false\n")
			responses, cancel, err := guest.startNativeGuest(steamTestConnect, "fixture link")
			if err != nil {
				t.Fatal(err)
			}
			defer cancel()
			select {
			case result := <-responses:
				if result.Err == nil || !strings.Contains(result.Err.Error(), test.reason) || result.Assembly != "" {
					t.Fatal("a plan with the wrong world or sharing preference released Steam")
				}
			case <-service.fetching:
				t.Fatal("an unusable invitation started downloading the host’s files")
			case <-time.After(8 * time.Second):
				t.Fatal("Steam did not receive a rejection")
			}
		})
	}
}

func TestNativeGuestRetiresManualPublicPreparation(t *testing.T) {
	var guest App
	for _, action := range []string{"host", "scan", "publish", "reveal", "review", "approve"} {
		request := httptest.NewRequest(http.MethodPost, "/api/preflight", strings.NewReader(`{"action":"`+action+`"}`))
		reply := httptest.NewRecorder()
		guest.postPreflight(reply, request)
		if reply.Code != http.StatusGone {
			t.Fatalf("public manual preparation action %q is still available", action)
		}
	}
}
