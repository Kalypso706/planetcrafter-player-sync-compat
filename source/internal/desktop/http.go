package desktop

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/repair"
)

type result struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	ID    string `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
}

func (a *App) Start(ctx context.Context) { a.start(ctx) }

func (a *App) Handler() http.Handler {
	return a.handler(officialPackExchange())
}

func (a *App) handler(exchange packExchangeHTTP) http.Handler {
	mux := http.NewServeMux()
	a.registerDesktopRoutes(mux)
	mux.HandleFunc("GET /api/library", a.libraryRequest)
	mux.HandleFunc("POST /api/library", a.libraryRequest)
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, a.snapshot()) })
	mux.HandleFunc("GET /api/desktop-info", a.desktopInfo)
	mux.HandleFunc("POST /api/desktop-event", a.desktopEvent)
	mux.HandleFunc("GET /api/profile-vault/key", a.getProfileVaultKey)
	mux.HandleFunc("POST /api/profile-vault/key", a.postProfileVaultKey)
	mux.HandleFunc("GET /api/desktop-update", a.getDesktopUpdate)
	mux.HandleFunc("POST /api/desktop-update", a.postDesktopUpdate)
	mux.HandleFunc("GET /api/setup", a.getSetup)
	mux.HandleFunc("POST /api/setup", a.runSetup)
	mux.HandleFunc("GET /api/initialization", a.getInitialization)
	mux.HandleFunc("POST /api/initialization", a.postInitialization)
	mux.HandleFunc("GET /api/steam-route", a.getSteamRoute)
	mux.HandleFunc("GET /api/steam-launch-options", a.getSteamLaunchOptions)
	mux.HandleFunc("POST /api/steam-launch-options", a.postSteamLaunchOptions)
	mux.HandleFunc("POST /api/steam-guest", a.steamGuestHandoff)
	mux.HandleFunc("POST /api/steam-route", a.postSteamRoute)
	mux.HandleFunc("GET /api/modpack-profiles", a.getPackProfiles)
	mux.HandleFunc("POST /api/modpack-profiles", a.postPackProfiles)
	mux.HandleFunc("GET /api/profile-inventory", a.getProfileInventory)
	mux.HandleFunc("POST /api/profile-inventory", a.postProfileInventory)
	mux.HandleFunc("GET /api/mod-manager", a.getModManager)
	mux.HandleFunc("POST /api/mod-manager", a.postModManager)
	mux.HandleFunc("GET /api/vortex-profiles", a.getVortexProfiles)
	mux.HandleFunc("GET /api/guest-session", a.guestSessionStatus)
	mux.HandleFunc("GET /api/guest-session/history", a.guestHistoryStatus)
	mux.HandleFunc("POST /api/guest-session", a.guestSessionHandler(exchange))
	mux.HandleFunc("POST /api/launch", a.launchModpack)
	mux.HandleFunc("GET /api/host-launch", a.getHostLaunch)
	mux.HandleFunc("POST /api/host-launch", a.postHostLaunch)
	mux.HandleFunc("GET /api/preflight", a.getPreflight)
	mux.HandleFunc("POST /api/preflight", a.postPreflight)
	mux.HandleFunc("GET /api/presence", a.getPresence)
	mux.HandleFunc("GET /api/friend-drop", a.getFriendDropSuggestion)
	mux.HandleFunc("POST /api/friend-drop", a.postFriendDropSuggestion)
	mux.HandleFunc("POST /api/friend-drop/dispatch", a.dispatchFriendDrop)
	mux.HandleFunc("GET /api/play", a.getPlay)
	mux.HandleFunc("POST /api/play/select", a.selectPlayFriend)
	mux.HandleFunc("POST /api/play/bridge", a.handlePlayBridge)
	mux.HandleFunc("POST /api/invite/bridge", a.handleSteamInviteBridge(exchange))
	mux.HandleFunc("POST /api/settings", a.setSettings)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'")
		w.Header().Set("Cache-Control", "no-store")
		if r.Host != a.address {
			writeError(w, http.StatusForbidden, errors.New("unexpected loopback host"))
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+a.address {
			writeError(w, http.StatusForbidden, errors.New("unexpected browser origin"))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get("Origin") != "http://"+a.address ||
				subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(a.csrf)) != 1 {
				writeError(w, http.StatusForbidden, errors.New("reload Player Sync to refresh the session"))
				return
			}
			if r.Method == http.MethodPost && initializationConflicts(r.URL.Path) {
				a.mu.Lock()
				active := a.initializationActiveLocked()
				updating := a.vortexUpgrade.view.Phase == "pending"
				a.mu.Unlock()
				if active {
					if updating {
						writeError(w, http.StatusConflict, errors.New("Wait for Vortex to finish updating Player Sync before changing the installation or launching."))
						return
					}
					writeError(w, http.StatusConflict, errors.New("Finish or cancel multiplayer setup before changing the installation or starting another launch."))
					return
				}
			}
			if r.URL.Path != "/api/desktop-update" {
				done, ok := a.beginDesktopOperation()
				if !ok {
					writeError(w, http.StatusConflict, errors.New("Player Sync is preparing to restart."))
					return
				}
				defer done()
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, result{Error: redact(err.Error())})
}

func readJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeError(w, 415, errors.New("expected JSON"))
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 196608))
	d.DisallowUnknownFields()
	err := d.Decode(into)
	if err == nil {
		var extra any
		if err = d.Decode(&extra); errors.Is(err, io.EOF) {
			return true
		}
	}
	writeError(w, 400, errors.New("invalid JSON request"))
	return false
}

func (a *App) getSteamRoute(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.steamRouteView(r.Context()))
}

func (a *App) postSteamRoute(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action   string `json:"action"`
		Revision string `json:"revision"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if !readJSON(w, r, &req) {
		return
	}
	if req.Action != "enable" && req.Action != "restore" && req.Action != "switch" {
		writeError(w, http.StatusBadRequest, errors.New("choose enable, switch or restore for Steam launch options"))
		return
	}
	view, err := a.changeSteamRoute(r.Context(), req.Action, req.Revision)
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) setSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		settings
		Manager string `json:"manager"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	s := req.settings
	if req.Manager != "" && !namedManager(req.Manager) {
		writeError(w, 400, errors.New("choose a supported mod manager"))
		return
	}
	var err error
	s.Server, err = serviceURL(strings.TrimSpace(s.Server))
	if err == nil && strings.TrimSpace(s.Root) != "" {
		s.Root, err = resolveRoot(s.Root)
	} else {
		s.Root = ""
	}
	if err == nil {
		if s.PublicKey == "" && s.Server == defaultService {
			s.PublicKey = DefaultPublicKey
		}
		if s.PublicKey != "" {
			_, err = publicKey(s.PublicKey)
		}
	}
	if err != nil {
		writeError(w, 400, err)
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	c := a.config
	sessionInUse := a.sessionOwnsLaunchLocked()
	a.mu.Unlock()
	previous := c.settings
	if sessionInUse && (s.Root != previous.Root || (req.Manager != "" && req.Manager != selectedManager(c, previous.Root))) {
		writeError(w, http.StatusConflict, errors.New("end the temporary session and close the game before switching installations"))
		return
	}
	if s.Root != "" {
		manager := req.Manager
		if manager == "" {
			manager = selectedManager(c, s.Root)
		}
		if manager == "manual" {
			if err := checkManagerEvidence(s.Root); err != nil {
				writeError(w, 409, err)
				return
			}
		}
		c.Managers = maps.Clone(c.Managers)
		c.Managers[s.Root] = manager
	}
	if previous.Server == defaultService && s.Server != defaultService && s.PublicKey == DefaultPublicKey {
		s.PublicKey = ""
	}
	c.settings = s
	if err := a.save(c); err != nil {
		writeError(w, 500, err)
		return
	}
	a.mu.Lock()
	previousWorkflowScope := a.workflowScopeLocked()
	previousSuggestionSelection := a.suggestionSelectionLocked()
	a.config = c
	if previous.Root != c.Root || previousWorkflowScope.manager != selectedManager(c, c.Root) {
		generation := a.managerFollow.generation + 1
		a.managerFollow = managerSelectionTracker{generation: generation}
	}
	a.reconcileGuestPackageRecoveryLocked()
	if previousSuggestionSelection != a.suggestionSelectionLocked() {
		a.invalidateSuggestionsLocked()
	}
	if previousWorkflowScope != a.workflowScopeLocked() {
		a.supportShortcut.generation++
		a.supportShortcut.configured = false
		a.invalidateWorkflowReportsLocked()
		a.syncAssistantScopeLocked()
		a.syncProfileInventoryLocked()
	}
	if s.Root != previous.Root {
		a.invalidateLiveRepairScopeLocked()
		a.mods, a.events, a.drafts, a.repairs = nil, nil, nil, nil
		a.addons = nil
		a.f7 = f7View{}
		a.bindings = bindingView{}
		a.clearSteamInvitePresenceLocked()
		a.friendDiagnostics = friendDiagnostics{}
		a.sessionCompatibility = sessionCompatibilityView{}
	}
	if s.Server != previous.Server || s.PublicKey != previous.PublicKey {
		a.connected, a.problem, a.catalogue, a.repairs = false, "", nil, nil
		a.addons, a.addonsProblem = nil, ""
	}
	a.mu.Unlock()
	if s.Root != previous.Root {
		a.friends.mu.Lock()
		outcome := a.friends.maintain(time.Now(), s.Root)
		a.friends.mu.Unlock()
		a.auditFriend(outcome)
	}
	if a.autoProvision {
		a.chooseProvisionTarget("")
	}
	a.signalRefresh()
	writeJSON(w, 200, result{OK: true})
}

func (a *App) setMapping(w http.ResponseWriter, r *http.Request) {
	var m mapping
	if !readJSON(w, r, &m) {
		return
	}
	repo, err := repoName(m.Upstream)
	if err != nil || len(m.Source) > 120 {
		if err == nil {
			err = errors.New("log source must fit within 120 bytes")
		}
		writeError(w, 400, err)
		return
	}
	m.Upstream, m.Source = repo, strings.TrimSpace(m.Source)
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	c := a.config
	var found bool
	for _, existing := range a.mods {
		found = found || existing.Path == m.Path
	}
	a.mu.Unlock()
	if !found || c.Root == "" {
		writeError(w, 404, errors.New("choose a discovered DLL in the selected installation"))
		return
	}
	c.Mappings = maps.Clone(c.Mappings)
	sub := maps.Clone(c.Mappings[c.Root])
	if sub == nil {
		sub = map[string]mapping{}
	}
	if m.Source == "" && m.Upstream == "" {
		delete(sub, m.Path)
	} else {
		sub[m.Path] = m
	}
	c.Mappings[c.Root] = sub
	if err := a.save(c); err != nil {
		writeError(w, 500, err)
		return
	}
	a.mu.Lock()
	a.config = c
	for i := range a.mods {
		if a.mods[i].Path == m.Path {
			a.mods[i].mapping = m
		}
	}
	a.mu.Unlock()
	writeJSON(w, 200, result{OK: true})
}

func (a *App) selectedRoot() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.config.Root == "" {
		return "", errors.New("select a BepInEx installation first")
	}
	return a.config.Root, nil
}

func (a *App) serveScreenshot(w http.ResponseWriter, r *http.Request) {
	p, err := a.selectedRuntimeRoot()
	if err != nil {
		writeError(w, 404, err)
		return
	}
	root, err := os.OpenRoot(p)
	if err != nil {
		writeError(w, 404, err)
		return
	}
	defer root.Close()
	image, err := screenshot(root, r.URL.Query().Get("id"))
	if err != nil {
		writeError(w, 404, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(image)
}

type reportForm struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Mod        string `json:"mod"`
	Summary    string `json:"summary"`
	Log        string `json:"log"`
	Screenshot bool   `json:"screenshot"`
	Consent    bool   `json:"consent"`
}

func (a *App) report(w http.ResponseWriter, r *http.Request) {
	var form reportForm
	if !readJSON(w, r, &form) {
		return
	}
	if !form.Consent || (form.Kind != "bug" && form.Kind != "repair") ||
		len(strings.TrimSpace(form.Summary)) == 0 || len(form.Summary) > 4000 || len(form.Log) > 64<<10 || len(form.Mod) > 240 {
		writeError(w, 400, errors.New("review the report, enter a summary, and confirm sharing"))
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	c := a.config.settings
	draftRoot := a.runtimeRootLocked()
	a.mu.Unlock()
	var root *os.Root
	var image []byte
	if form.ID != "" {
		if draftRoot == "" {
			writeError(w, 400, errors.New("select the draft’s installation first"))
			return
		}
		var err error
		root, err = os.OpenRoot(draftRoot)
		if err != nil {
			writeError(w, 404, err)
			return
		}
		defer root.Close()
		if _, err := readDraft(root, form.ID); err != nil {
			writeError(w, 404, err)
			return
		}
		if form.Screenshot {
			image, err = screenshot(root, form.ID)
			if err != nil {
				writeError(w, 400, err)
				return
			}
		}
	} else if form.Screenshot {
		writeError(w, 400, errors.New("select a screenshot from a game draft"))
		return
	}
	data, err := json.Marshal(a.reportFields(form.Kind, form.Mod, form.Summary, form.Log, base64.StdEncoding.EncodeToString(image)))
	if err != nil {
		writeError(w, 400, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	receipt, err := a.sendReport(ctx, c.Server, data, form.ID)
	if err != nil {
		message := "Could not send report."
		if form.ID != "" {
			message += " The draft is still available."
		}
		a.flag("Report sends failed", "error", message)
		writeError(w, 502, err)
		return
	}
	a.flag("Reports sent", "info", "Sent report "+receipt)
	if root != nil {
		if err := removeDraft(root, form.ID); err != nil {
			a.flag("Draft cleanup failures", "warn", "Report was sent. Its local draft could not be fully removed.")
		}
		a.dropViewDraft(form.ID)
	}
	writeJSON(w, 200, result{OK: true, ID: receipt})
}

type reportHTTPError struct {
	code       int
	retryAfter time.Duration
}

func (e reportHTTPError) Error() string {
	return fmt.Sprintf("report service returned HTTP %d", e.code)
}

func (a *App) sendReport(ctx context.Context, address string, body []byte, operationID string) (string, error) {
	return a.sendReportHTTP(ctx, address, body, operationID, false)
}

func (a *App) sendReportAttempt(ctx context.Context, address string, body []byte, operationID string) (string, error) {
	return a.sendReportHTTP(ctx, address, body, operationID, true)
}

func (a *App) sendReportHTTP(ctx context.Context, address string, body []byte, operationID string, single bool) (string, error) {
	base, err := serviceURL(address)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/reports", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if operationID != "" {
		if !bindingSessionID.MatchString(operationID) {
			return "", errors.New("invalid report operation ID")
		}
		req.Header.Set("Idempotency-Key", strings.ToLower(operationID))
	}
	if single {
		// The bridge or startup worker controls retries. Prevent the HTTP
		// transport from silently replaying an idempotent request itself.
		req.GetBody = nil
	}
	resp, err := a.client.Do(req)
	if err != nil {
		if single {
			return "", reportTransportError{err}
		}
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var after time.Duration
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
			after = parseReportRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		}
		return "", reportHTTPError{code: resp.StatusCode, retryAfter: after}
	}
	var receipt result
	if single {
		// After a successful response, malformed acknowledgement is a
		// permanent failure. It may have been committed upstream already.
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
		if err != nil || len(body) > 4096 || json.Unmarshal(body, &receipt) != nil ||
			!validReportReceipt.MatchString(receipt.ID) {
			return "", errors.New("service returned an invalid report receipt")
		}
		return receipt.ID, nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&receipt); err != nil || receipt.ID == "" || len(receipt.ID) > 100 {
		return "", errors.New("service returned an invalid report receipt")
	}
	return receipt.ID, nil
}

func removeDraft(root *os.Root, id string) error {
	d, err := readDraft(root, id)
	if err != nil {
		return err
	}
	// Remove the draft first so it cannot appear as a second submission.
	if err := root.Remove(outbox + "/" + d.ID + ".json"); err != nil {
		return err
	}
	if d.Screenshot != "" {
		err := root.Remove(outbox + "/" + d.Screenshot)
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (a *App) dropViewDraft(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, d := range a.drafts {
		if d.ID == id {
			a.drafts = append(a.drafts[:i], a.drafts[i+1:]...)
			return
		}
	}
}

type changeForm struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

func (a *App) discard(w http.ResponseWriter, r *http.Request) {
	var form changeForm
	if !readJSON(w, r, &form) {
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	p, err := a.selectedRuntimeRoot()
	if err != nil {
		writeError(w, 400, err)
		return
	}
	root, err := os.OpenRoot(p)
	if err != nil {
		writeError(w, 400, err)
		return
	}
	defer root.Close()
	if err := removeDraft(root, form.ID); err != nil {
		writeError(w, 400, err)
		return
	}
	a.dropViewDraft(form.ID)
	a.flag("Drafts discarded", "info", "Discarded a local report draft")
	writeJSON(w, 200, result{OK: true})
}

func closedGame(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	running, err := gameRunning(ctx)
	if err != nil {
		return fmt.Errorf("could not confirm that the game is closed: %w", err)
	}
	if running {
		return errors.New("save and exit The Planet Crafter before changing a DLL")
	}
	return nil
}

func (a *App) apply(w http.ResponseWriter, r *http.Request) {
	var form changeForm
	if !readJSON(w, r, &form) {
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	c := a.config.settings
	var m mod
	for _, candidate := range a.mods {
		if candidate.Path == form.Path {
			m = candidate
			break
		}
	}
	a.mu.Unlock()
	if err := a.legacyAllowed(c.Root); err != nil {
		a.flag("Legacy writes blocked", "warn", err.Error())
		writeError(w, 409, err)
		return
	}
	key, err := publicKey(c.PublicKey)
	if err != nil || c.Root == "" || m.Path == "" {
		writeError(w, 400, errors.New("select a discovered plugin and configure a trusted repair key"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	items, err := a.fetchCatalogue(ctx, c.Server)
	if err != nil {
		writeError(w, 502, err)
		return
	}
	for _, item := range items {
		p := item.Patch
		if p.ID != form.ID || item.Status != "active" || !patchMatchesMapping(p, m) {
			continue
		}
		err = repair.Verify(p, key)
		if err == nil {
			err = closedGame(ctx)
		}
		if err == nil {
			err = a.legacyAllowed(c.Root)
		}
		if err == nil {
			err = repair.Apply(c.Root, filepath.FromSlash(m.Path), p, key)
		}
		if err != nil {
			a.flag("Repair applies failed", "error", err.Error())
			writeError(w, 409, err)
			return
		}
		a.flag("Repairs applied", "info", "Applied signed repair for "+p.Mod)
		writeJSON(w, 200, result{OK: true})
		return
	}
	writeError(w, 409, errors.New("this repair is no longer active or does not match the mapped plugin"))
}

func (a *App) undo(ctx context.Context, root, id string) error {
	if err := a.legacyAllowed(root); err != nil {
		return err
	}
	if err := closedGame(ctx); err != nil {
		return err
	}
	if err := a.legacyAllowed(root); err != nil {
		return err
	}
	return repair.Undo(root, id)
}

func (a *App) undoHandler(w http.ResponseWriter, r *http.Request) {
	var form changeForm
	if !readJSON(w, r, &form) {
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	root, err := a.selectedRoot()
	if err == nil {
		err = a.undo(r.Context(), root, form.ID)
	}
	if err != nil {
		a.flag("Repair undos failed", "warn", err.Error())
		writeError(w, 409, err)
		return
	}
	a.flag("Repairs undone", "info", "Restored the DLL from before the community repair")
	writeJSON(w, 200, result{OK: true})
}
