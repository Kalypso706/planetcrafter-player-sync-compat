package desktop

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"planetcrafter-player-sync/internal/repair"
)

const defaultService = "https://playersync.active-iq.com"

// DefaultPublicKey may be set at build time for the official service.
var DefaultPublicKey = "p2i6OuyL2wygVkS9H/AKLpnqHoAITM2rszyXenoh6kc="

type Options struct {
	AutoProvision              bool
	Dir, Root, Server, Address string
	DesktopUpdateRoot          string
	DesktopUpdateStop          func()
}

type settings struct {
	Root      string `json:"root"`
	Server    string `json:"server"`
	PublicKey string `json:"public_key"`
}

type config struct {
	settings
	Mappings        map[string]map[string]mapping        `json:"mappings"`
	Managers        map[string]string                    `json:"managers"`
	F7Owners        map[string]map[string]string         `json:"f7_owners,omitempty"`
	StartupProfiles map[string]initializedManagerProfile `json:"startup_profiles,omitempty"`
	WorkflowReports bool                                 `json:"workflow_reports,omitempty"`
	Assistant       bool                                 `json:"assistant,omitempty"`

	HideSupportShortcut map[string]bool `json:"hide_support_shortcut,omitempty"`
	ProfileVaultEnabled bool            `json:"profile_vault_enabled,omitempty"`
	ProfileVaultDelete  bool            `json:"profile_vault_delete_pending,omitempty"`
	SupportPatches      bool            `json:"support_patches,omitempty"`
}

type mapping struct {
	Path     string `json:"path"`
	Upstream string `json:"upstream"`
	Source   string `json:"source"`
}

type mod struct {
	mapping
	Name string `json:"name"`
}

type event struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Source  string    `json:"source"`
	Message string    `json:"message"`
}

type draft struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Mod        string `json:"mod"`
	Summary    string `json:"summary"`
	Log        string `json:"log"`
	Screenshot string `json:"screenshot"`
}

type catalogueItem struct {
	Patch  repair.Patch `json:"patch"`
	Status string       `json:"status"`
	Reason string       `json:"reason"`
}

type repairView struct {
	ID        string `json:"id"`
	Mod       string `json:"mod"`
	Version   string `json:"version"`
	Notes     string `json:"notes"`
	PR        string `json:"pr"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`
	Verified  bool   `json:"verified"`
	Installed string `json:"installed"`
}

type counter struct {
	Name  string `json:"name"`
	Count uint64 `json:"count"`
}

type stateView struct {
	settings
	WorkflowReports          bool              `json:"workflow_reports"`
	WorkflowReportsAvailable bool              `json:"workflow_reports_available"`
	Edition                  string            `json:"edition,omitempty"`
	GameState                string            `json:"game_state,omitempty"`
	CSRF                     string            `json:"csrf"`
	Roots                    []string          `json:"roots"`
	Mods                     []mod             `json:"mods"`
	Events                   []event           `json:"events"`
	Drafts                   []draft           `json:"drafts"`
	Repairs                  []repairView      `json:"repairs"`
	Connected                bool              `json:"connected"`
	Problem                  string            `json:"problem"`
	Stats                    []counter         `json:"stats"`
	GameOpen                 bool              `json:"game_open"`
	Manager                  string            `json:"manager"`
	ManagerSelection         *managerSelection `json:"manager_selection,omitempty"`
	ManagerLoadedSelection   *managerSelection `json:"manager_loaded_selection,omitempty"`
	LegacyWrites             bool              `json:"legacy_writes"`
	ManagerProblem           string            `json:"manager_problem"`
	Addons                   []addonView       `json:"addons"`
	AddonsProblem            string            `json:"addons_problem"`
	F7                       f7View            `json:"f7"`
	Bindings                 bindingView       `json:"bindings"`
	DesktopUpdate            desktopUpdateView `json:"desktop_update"`
	Suggestions              suggestionsView   `json:"suggestions"`

	RemoteSupportShortcut remoteSupportShortcutView `json:"remote_support_shortcut"`

	SessionCompatibility sessionCompatibilityView `json:"session_compatibility"`
	GuestSession         guestSessionView         `json:"guest_session"`
	HostLaunch           hostLaunchView           `json:"host_launch"`
	Lifecycle            lifecycleView            `json:"lifecycle"`
	LiveRepairs          liveRepairView           `json:"liveRepairs"`
	RuntimeModStatus     runtimeModStatusView     `json:"runtime_mod_status"`
	SteamInviteBridge    string                   `json:"steam_invite_bridge"`
	SteamInviteWorld     string                   `json:"steam_invite_world,omitempty"`
	SteamInviteRefusal   string                   `json:"steam_invite_refusal,omitempty"`
	SteamLaunchHint      *steamLaunchProgress     `json:"steam_launch_hint,omitempty"`
}

type App struct {
	desktopUpdater       *desktopUpdater
	suggestions          desktopSuggestions
	suggestionsMu        sync.Mutex
	assistant            assistantState
	profileInventory     profileInventoryState
	profileVault         profileVaultState
	profileVaultFactory  func([]byte) (profileVaultRemote, error)
	profileVaultCapture  func(context.Context, [32]byte) (vaultProfile, error)
	isolatedPlay         *isolatedPlayRuntime
	modManagerMu         sync.Mutex
	workflow             workflowReporter
	supportShortcut      remoteSupportShortcutState
	startupMod           startupModDiagnostics
	modFailures          modFailureLedger
	liveRepairs          liveRepairDesktop
	liveRecipes          liveRecipeBook
	liveRecipeMu         sync.Mutex
	liveModules          liveModuleBook
	liveModuleMu         sync.Mutex
	liveModuleFiles      liveModuleFiles
	runtimeMods          runtimeModDesktop
	repairChannel        repairChannelBroker
	repairPeer           repairPeerCoordinator
	preparation          *preflightJob
	preparationClient    preflightTransport
	preflightLaunchGuest func(context.Context, string, string, sessionManifest, map[string][]byte, bool) error
	preparationPackages  preparationPackageCache
	presence             *presenceBinding
	presenceClient       presenceTransport
	presenceDetect       func(context.Context) (string, error)
	presenceFriends      func(context.Context, string) map[string]string
	friendDrop           *friendDropSession
	friendDropUploadMu   sync.Mutex

	autoProvision       bool
	provision           provisionState
	initialization      *initializationJob
	vortexUpgrade       vortexUpgradeJob
	managerFollow       managerSelectionTracker
	lastLifecycle       lifecycleView
	direct              directState
	mu                  sync.Mutex
	operations          sync.Mutex
	dir                 string
	csrf                string
	address             string
	config              config
	diskRevision        configRevision
	roots               []string
	mods                []mod
	events              []event
	drafts              []draft
	repairs             []repairView
	addons              []addonView
	addonsProblem       string
	f7                  f7View
	bindings            bindingView
	lastLiveBinding     string
	retiredBindings     [8]string
	nextRetiredBinding  int
	steamInvitePresence steamInvitePresence
	steamManagerHost    *steamManagerInviteTarget
	steamLaunchHint     steamLaunchHintState
	steamWrapper        steamWrapperRequest
	steamOptions        steamOptionsSetup
	steamLibraryLaunch  steamLaunchObservation
	gameLaunch          *gameLaunchReservation
	catalogue           []catalogueItem
	connected           bool
	problem             string
	gameOpen            bool
	gameState           string
	counters            map[string]uint64
	suppressed          map[string]bool
	lastRefresh         time.Time
	refresh             chan struct{}
	client              *http.Client
	checkGame           func(context.Context) (bool, error)
	checkHostManager    func(context.Context, string) (bool, error)
	allowGameSend       func(string) bool
	launchMu            sync.Mutex
	lastLaunch          time.Time
	launchCommand       func(string, string) (modpackLaunchCommand, error)
	launchInspect       func(string, string, string) setupInspection
	startLaunch         func(modpackLaunchCommand, func(error)) error

	sessionCompatibility sessionCompatibilityView
	friends              friendCoordinator
	friendDiagnostics    friendDiagnostics
	play                 playCoordinator
	support              supportCoordinator
	guestSession         *guestSession
	guestHistory         guestHistoryRecorder
	guestCacheWriting    bool // guarded by mu
	hostLaunch           *hostLaunchJob
	sessionParent        context.Context
	runtimeRoot          string
	sessionPrepareLaunch func(string, string, string, string) (sessionLaunch, error)
	steamHostOfferWorker func(packExchangeHTTP, *guestSession)
	sessionLocalOnly     bool
	sessionInbox         *sessionInboxRuntime
}

func New(options Options) (*App, error) {
	if !loopbackAddress(options.Address) {
		return nil, errors.New("desktop listener requires an IPv4 loopback address")
	}
	c := config{settings: settings{Root: options.Root, Server: options.Server}}
	if c.Server == "" {
		c.Server = defaultService
	}
	if c.Server == defaultService {
		c.PublicKey = DefaultPublicKey
	}
	if c.Root != "" {
		var err error
		c.Root, err = resolveRoot(c.Root)
		if err != nil {
			return nil, err
		}
	}
	saved, revision, err := readSettingsFile(filepath.Join(options.Dir, "settings.json"))
	if err != nil {
		return nil, err
	}
	if revision.present {
		if err := json.Unmarshal(saved, &c); err != nil {
			return nil, fmt.Errorf("read settings: %w", err)
		}
	}
	if c.Mappings == nil {
		c.Mappings = make(map[string]map[string]mapping)
	}
	if c.Managers == nil {
		c.Managers = make(map[string]string)
	}
	if _, err := serviceURL(c.Server); err != nil {
		return nil, err
	}
	if c.Root != "" {
		if !filepath.IsAbs(c.Root) || !strings.EqualFold(filepath.Base(c.Root), "BepInEx") {
			return nil, errors.New("stored path must name an absolute BepInEx folder")
		}
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return nil, err
	}
	return &App{
		desktopUpdater: newDesktopUpdater(options.DesktopUpdateRoot, options.DesktopUpdateStop),
		autoProvision:  options.AutoProvision,
		liveRepairs:    newLiveRepairDesktop(),
		profileVault:   newProfileVaultState(),
		address:        options.Address, csrf: hex.EncodeToString(token), dir: options.Dir,
		config: c, roots: discoverRoots(), refresh: make(chan struct{}, 1), counters: make(map[string]uint64),
		diskRevision: revision,
		suppressed:   make(map[string]bool), gameOpen: true,
		client:        &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		checkGame:     gameRunning,
		allowGameSend: func(server string) bool { return server == defaultService },
		launchCommand: resolveModpackLaunchCommand,
		launchInspect: inspectSetup,
		startLaunch:   startModpackLaunch,
	}, nil
}

func loopbackAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	return err == nil && host == "127.0.0.1" && port != ""
}

func serviceURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.Opaque != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && u.Hostname() == "127.0.0.1")) {
		return "", errors.New("enter an HTTPS service origin or an HTTP address on 127.0.0.1")
	}
	return strings.TrimSuffix(u.String(), "/"), nil
}

func (a *App) save(c config) error {
	if err := os.MkdirAll(a.dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(a.dir, ".settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	data, err := json.Marshal(c)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	cerr := f.Close()
	if err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	path := filepath.Join(a.dir, "settings.json")
	_, current, err := readSettingsFile(path)
	if err != nil {
		return err
	}
	if current != a.diskRevision {
		return errors.New("settings changed outside this process. Reopen Player Sync before saving.")
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	a.diskRevision = configRevision{present: true, hash: sha256.Sum256(data)}
	return nil
}

type configRevision struct {
	present bool
	hash    [sha256.Size]byte
}

func readSettingsFile(path string) ([]byte, configRevision, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, configRevision{}, nil
	}
	if err != nil {
		return nil, configRevision{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	const limit = 1 << 20
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, configRevision{}, errors.New("settings must be a regular file within the size limit")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, configRevision{}, err
	}
	if len(data) > limit {
		return nil, configRevision{}, errors.New("settings size exceeds the read limit")
	}
	return data, configRevision{present: true, hash: sha256.Sum256(data)}, nil
}

func (a *App) snapshot() stateView {
	a.mu.Lock()
	defer a.mu.Unlock()
	manager := selectedManager(a.config, a.config.Root)
	stats := make([]counter, 0, len(a.counters))
	for name, count := range a.counters {
		stats = append(stats, counter{name, count})
	}
	sort.Slice(stats, func(i, j int) bool { return stats[i].Name < stats[j].Name })
	view := stateView{
		settings: a.config.settings, CSRF: a.csrf, Roots: a.roots,
		WorkflowReports:          a.config.WorkflowReports,
		WorkflowReportsAvailable: a.workflowAvailableLocked(),
		RemoteSupportShortcut:    a.remoteSupportShortcutLocked(),
		Events:                   append([]event(nil), a.events...),
		GameOpen:                 a.gameOpen, Stats: stats, Manager: manager,
		DesktopUpdate:     a.desktopUpdateSnapshot(),
		GuestSession:      a.guestSessionViewLocked(false),
		HostLaunch:        a.hostLaunchSnapshotLocked(time.Now()),
		SteamInviteBridge: a.steamInviteBridgeStatusLocked(time.Now()),
	}
	if view.SteamInviteBridge == "ready" || view.SteamInviteBridge == "inventory" {
		context := a.steamInvitePresence.context
		view.SteamInviteWorld = context.World
		if context.World == "hosting" {
			view.SteamInviteRefusal = context.Refusal
		}
	}
	if hint := a.steamLaunchHint; hint.view.Phase != "" && hint.root == a.config.Root && hint.manager == selectedManager(a.config, hint.root) && time.Now().Before(hint.forget) {
		progress := steamLaunchProgress{steamLaunchHintView: hint.view, PendingLaunch: a.pendingSteamLaunchLocked(time.Now())}
		if progress.PendingLaunch {
			progress.Preflight, progress.PreflightMessage = hint.preflight.State, hint.preflight.Message
		}
		view.SteamLaunchHint = &progress
	}
	if a.config.Root == "" {
		view.Bindings = bindingView{Status: "unselected", Stale: true, Problem: "Select a BepInEx profile in Settings."}
	} else if a.bindings.Status == "" {
		view.Bindings = bindingView{Status: "missing", Stale: true, Problem: "Waiting for the profile’s binding snapshot."}
	} else {
		view.Bindings = bindingAge(a.bindings, time.Now())
	}
	if view.Bindings.Rows == nil {
		view.Bindings.Rows = []bindingRow{}
	}
	view.SessionCompatibility = a.sessionCompatibility
	switch {
	case a.config.Root == "":
		view.SessionCompatibility = sessionCompatibilityView{Status: "unselected"}
	case view.SessionCompatibility.Status == "":
		view.SessionCompatibility = sessionCompatibilityView{Status: "missing"}
	case view.SessionCompatibility.Status == "mismatch" &&
		(view.Bindings.Stale || time.Since(time.Unix(view.SessionCompatibility.Updated, 0)) > sessionResultMaxAge):
		view.SessionCompatibility = sessionCompatibilityView{Status: "stale"}
	}
	a.populateDesktopStateLocked(&view)
	view.Lifecycle = a.lifecycleLocked(time.Now())
	return view
}

func (a *App) flag(name, level, msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now().UTC()
	a.counters[name]++
	a.record(event{now, level, "Player Sync", redact(msg)})
	a.workflowCaptureLocked(name, now)
}

// record is called with a.mu held. Counts outlive entries in this bounded view.
func (a *App) record(e event) {
	const capEvents = 150
	if len(a.events) == capEvents {
		copy(a.events, a.events[1:])
		a.events = a.events[:capEvents-1]
		a.counters["Older events omitted"]++
	}
	a.events = append(a.events, e)
}

func (a *App) start(ctx context.Context) {
	a.mu.Lock()
	a.sessionParent = ctx
	a.mu.Unlock()
	go a.watchGuestSession(ctx)
	if a.autoProvision {
		go a.recoverSessionRuns(ctx)
	}
	go a.watchPlay(ctx)
	go a.watchWorkflowReports(ctx)
	a.startDesktop(ctx)
}

func publicKey(raw string) (ed25519.PublicKey, error) {
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("repair public key must be 32 bytes in standard Base64")
	}
	return ed25519.PublicKey(key), nil
}
