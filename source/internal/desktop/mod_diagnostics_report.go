package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	modDiagnosticsVersion        = 1
	maxModDiagnosticsCounter     = 1_000_000
	maxModDiagnosticsLoaded      = 128
	maxModDiagnosticsReportBytes = 8 << 10

	modDiagnosticsIncidentName    = "Player Sync Mod Diagnostics"
	modDiagnosticsIncidentSummary = "Mod diagnostics detected a guest inventory callback issue."

	modFailureVersion = 1
	modFailureMaxAge  = 15 * time.Minute
	modFailureName    = "Player Sync Incident Diagnostics"
	modFailureSummary = "Player Sync encountered a multiplayer verification or invitation incident."

	droneCargoVersion = 1
	droneCargoName    = "Player Sync Logistics Diagnostics"
	droneCargoSummary = "Drone cargo was removed from the world after a delivery task ended before unloading."
)

var modFailureNumericVersion = regexp.MustCompile(`^[0-9]{1,5}(\.[0-9]{1,5}){1,3}$`)

// These fixed labels match the bridge's diagnostics allowlist. Every other
// BepInEx source is represented by Other, without its original name.
var modDiagnosticsSources = map[string]bool{
	"Other": true, "BepInEx": true, "Unity": true, "HarmonyX": true,
	"AutoMine": true, "BuildRestrictionTweaks": true, "Craft From Containers": true,
	"Quick Store": true, "Resource Scan": true, "Spawn Object": true,
	"Storage Customization": true, "Spiral Staircase": true, "Inventory Stacking": true,
	"Teleport Tablet": true, "Extra Arm Length": true, "Death Beacon": true,
	"zARCHITECT": true, "(Build) Freehand Placement": true, "Equipment Extend": true,
	"Item Finder": true, "Machine Outputs": true, "Recycle Trade": true,
	"Half Foundations": true, "Player Beacon": true, "Guest Inventory Guard": true,
	"Inventory Layout": true, "Launch Clearance": true, "Meteor Pickup": true,
	"ModConfMenu": true, "PlanetCrafter Player Sync": true, "Rover Gears": true,
	"Building Upgrade": true, "Quartz Extractors": true, "T2 Vault Storage": true,
	"AutoCrafter Limits Reworked": true, "Total Tokens": true, "CorridorsExtended": true,
	"Storage Crate Free Placement": true, "Quick Stash Nearby": true,
	"Base Storage Search & Pull": true, "Architect Preview Guard": true,
	"Storage Limits": true, "Copy Building": true, "HUD Metrics": true, "Trade Rocket Stacks": true,
}

type modDiagnosticsSource struct {
	Source  string `json:"source"`
	Debug   int    `json:"debug"`
	Info    int    `json:"info"`
	Message int    `json:"message"`
	Warning int    `json:"warning"`
	Error   int    `json:"error"`
	Fatal   int    `json:"fatal"`
}

type modDiagnosticsReport struct {
	Version             int                    `json:"version"`
	Loaded              int                    `json:"loaded"`
	Unknown             int                    `json:"unknown"`
	Dropped             int                    `json:"dropped"`
	QueueWatchdog       int                    `json:"queueWatchdog"`
	QueueEmpty          int                    `json:"queueEmpty"`
	MiningTimeout       int                    `json:"miningTimeout"`
	Sources             []modDiagnosticsSource `json:"sources"`
	Incident            *modFailureIncident    `json:"incident,omitempty"`
	DroneCargoDestroyed json.RawMessage        `json:"droneCargoDestroyed,omitempty"`
	RuntimeChanges      runtimeModChangesField `json:"runtimeChanges,omitzero"`
}

type modFailureIncident struct {
	Category string `json:"category"`
	Source   string `json:"source"`
	Version  string `json:"version"`
	Reason   string `json:"reason"`
	Stage    string `json:"stage"`
	Count    int    `json:"count"`
	At       int64  `json:"at"`
}

// The desktop supplies these fields after checking the fresh binding. They
// are not part of the game request schema.
type modFailureContext struct {
	Role           string `json:"role"`
	Manager        string `json:"manager"`
	DesktopVersion string `json:"desktopVersion"`
	InviteStage    string `json:"inviteStage"`
}

type modFailureLog struct {
	modDiagnosticsReport
	Context         *modFailureContext `json:"context,omitempty"`
	GameplayContext *gameplayContext   `json:"gameplayContext,omitempty"`
}

func (i modFailureIncident) valid(now time.Time) bool {
	if !modDiagnosticsSources[i.Source] || i.Count < 1 || !modDiagnosticsCounterBounded(i.Count) ||
		i.At <= 0 || i.At < now.Add(-modFailureMaxAge).Unix() || i.At > now.Add(5*time.Second).Unix() ||
		(i.Version != "" && (i.Source == "Other" || !modFailureNumericVersion.MatchString(i.Version))) {
		return false
	}
	switch i.Category {
	case "inventory":
		switch i.Stage {
		case "details", "open", "size", "read", "hash", "changed", "identity", "settings", "capture", "worker":
			return modFailureException(i.Reason)
		}
	case "steamInvite":
		if i.Source != "PlanetCrafter Player Sync" {
			return false
		}
		switch i.Stage {
		case "hookInstall", "desktopPoll", "nativeJoin", "transport", "timeout", "send", "stall":
			switch i.Reason {
			case "Unconfirmed", "Skipped", "Rejected", "Timeout", "UnsupportedDesktop":
				return true
			default:
				return modFailureException(i.Reason)
			}
		}
	}
	return false
}

func modFailureException(reason string) bool {
	switch reason {
	case "InvalidDataException", "FileNotFoundException", "DirectoryNotFoundException",
		"UnauthorizedAccessException", "IOException", "InvalidOperationException",
		"MissingMethodException", "ArgumentException", "CryptographicException",
		"SecurityException", "BadImageFormatException", "FormatException", "NotSupportedException",
		"OverflowException", "WebException", "TimeoutException", "OtherException":
		return true
	}
	return false
}

func modDiagnosticsCounterBounded(n int) bool {
	return n >= 0 && n <= maxModDiagnosticsCounter
}

// Drone cargo reports describe bounded inventory evidence rather than a log
// exception. Give them their own exact envelope and rebuild only the count.
func droneCargoAttachment(data []byte, form gameErrorForm) (string, error) {
	invalid := errors.New("drone cargo requires a standalone report with a valid count")
	if len(data) > maxModDiagnosticsReportBytes || form.Mod != droneCargoName || form.Summary != droneCargoSummary ||
		form.ModDiagnostics == nil {
		return "", invalid
	}
	outer, ok := exactDiagnosticObject(data)
	if !ok || len(outer) != 7 {
		return "", invalid
	}
	for _, key := range [...]string{"id", "session", "server", "mod", "summary", "consent", "modDiagnostics"} {
		if outer[key] == nil {
			return "", invalid
		}
	}
	fields, ok := exactDiagnosticObject(outer["modDiagnostics"])
	if !ok || string(fields["version"]) != "1" || fields["droneCargoDestroyed"] == nil {
		return "", invalid
	}
	var sources []json.RawMessage
	if json.Unmarshal(fields["sources"], &sources) != nil || sources == nil || len(sources) != 0 {
		return "", invalid
	}
	for key, value := range fields {
		switch key {
		case "version", "sources", "droneCargoDestroyed":
		case "loaded", "unknown", "dropped", "queueWatchdog", "queueEmpty", "miningTimeout":
			if string(value) != "0" {
				return "", invalid
			}
		default:
			return "", invalid
		}
	}
	var count int
	if err := json.Unmarshal(fields["droneCargoDestroyed"], &count); err != nil || count < 1 || !modDiagnosticsCounterBounded(count) {
		return "", invalid
	}
	// Use the existing v1 envelope, including its explicit zero fields. The
	// only input-dependent value retained is the validated positive integer.
	canonical := modDiagnosticsReport{
		Version: modDiagnosticsVersion, Sources: []modDiagnosticsSource{},
		DroneCargoDestroyed: []byte(strconv.Itoa(count)),
	}
	attachment, err := json.Marshal(canonical)
	return string(attachment), err
}

func exactDiagnosticObject(data []byte) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		token, err := d.Token()
		key, isKey := token.(string)
		if err != nil || !isKey || fields[key] != nil {
			return nil, false
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, false
		}
		fields[key] = value
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	_, err := d.Token()
	return fields, errors.Is(err, io.EOF)
}

// Rebuild the attachment from typed data so an unrecognized field or source
// can never be forwarded as part of a diagnostic report.
func (d *modDiagnosticsReport) attachment(standalone bool) (string, error) {
	attachment, _, err := d.attachmentAt(standalone, time.Now(), nil, nil, "")
	return attachment, err
}

func (d *modDiagnosticsReport) attachmentAt(standalone bool, now time.Time, evidence *modFailureContext, gameplay *gameplayContext, source string) (string, int, error) {
	if d != nil && d.DroneCargoDestroyed != nil {
		return "", 0, errors.New("drone cargo requires a standalone report")
	}
	if gameplay != nil && (d == nil || standalone || evidence != nil || d.Incident != nil || !gameplay.valid()) {
		return "", 0, errors.New("gameplay context requires an ordinary error with mod diagnostics")
	}
	if d == nil {
		if standalone {
			return "", 0, errors.New("the report does not contain mod diagnostics")
		}
		return "", 0, nil
	}
	if d.Version != modDiagnosticsVersion || d.Loaded < 0 || d.Loaded > maxModDiagnosticsLoaded ||
		d.Sources == nil || len(d.Sources) > len(modDiagnosticsSources) {
		return "", 0, errors.New("the mod diagnostics have an unsupported format")
	}
	for _, n := range [...]int{d.Unknown, d.Dropped, d.QueueWatchdog, d.QueueEmpty, d.MiningTimeout} {
		if !modDiagnosticsCounterBounded(n) {
			return "", 0, errors.New("the mod diagnostics contain invalid counts")
		}
	}
	if standalone && d.QueueWatchdog == 0 && d.QueueEmpty == 0 && d.MiningTimeout == 0 {
		return "", 0, errors.New("the standalone mod diagnostics do not describe an incident")
	}
	if d.Incident != nil && (standalone || !d.Incident.valid(now)) {
		return "", 0, errors.New("the mod diagnostics contain invalid first-failure evidence")
	}
	if !d.RuntimeChanges.IsZero() &&
		(d.RuntimeChanges.invalid || standalone || evidence != nil || d.Incident != nil || !d.RuntimeChanges.value.valid()) {
		return "", 0, errors.New("runtime change evidence requires an ordinary error with a valid mod snapshot")
	}
	seen := make(map[string]bool, len(d.Sources))
	for _, source := range d.Sources {
		if !modDiagnosticsSources[source.Source] || seen[source.Source] {
			return "", 0, errors.New("the mod diagnostics contain an unrecognized or repeated source")
		}
		seen[source.Source] = true
		for _, n := range [...]int{source.Debug, source.Info, source.Message, source.Warning, source.Error, source.Fatal} {
			if !modDiagnosticsCounterBounded(n) {
				return "", 0, errors.New("the mod diagnostics contain invalid source counts")
			}
		}
	}
	report := modFailureLog{modDiagnosticsReport: *d, Context: evidence, GameplayContext: gameplay}
	report.Sources = slices.Clone(d.Sources)
	slices.SortFunc(report.Sources, func(a, b modDiagnosticsSource) int {
		return strings.Compare(a.Source, b.Source)
	})
	return encodeModDiagnostics(report, source)
}

// Reserve room for the existing report evidence. If the runtime snapshot is
// too large, retain recent changes and the reported mod before other status
// rows. Trim a copy so receipt retries and other views keep their inputs.
func encodeModDiagnostics(report modFailureLog, source string) (string, int, error) {
	if report.RuntimeChanges.value != nil {
		snapshot := *report.RuntimeChanges.value
		snapshot.Mods = slices.Clone(snapshot.Mods)
		slices.SortFunc(snapshot.Mods, func(a, b runtimeModStatus) int {
			if (a.Source == source) != (b.Source == source) {
				if a.Source == source {
					return -1
				}
				return 1
			}
			return strings.Compare(a.Source, b.Source)
		})
		report.RuntimeChanges.value = &snapshot
	}
	omitted := 0
	for {
		data, err := json.Marshal(report)
		if err != nil {
			return "", 0, errors.New("could not encode the mod diagnostics")
		}
		if len(data) <= maxModDiagnosticsReportBytes {
			return string(data), omitted, nil
		}
		snapshot := report.RuntimeChanges.value
		if snapshot == nil || len(snapshot.Mods)+len(snapshot.Changes) == 0 {
			return "", 0, errors.New("could not encode the mod diagnostics within the report limit")
		}
		if len(snapshot.Mods) > 0 {
			snapshot.Mods = snapshot.Mods[:len(snapshot.Mods)-1]
		} else {
			snapshot.Changes = snapshot.Changes[:len(snapshot.Changes)-1]
		}
		snapshot.Dropped = min(snapshot.Dropped+1, maxModDiagnosticsCounter)
		omitted++
	}
}

type modFailureMemo struct {
	incident  modFailureIncident
	operation string
	context   modFailureContext
	body      []byte
}

// Keep only the latest evidence per supported category. The registration
// route is serialized by operations, and a.mu protects this session cache.
type modFailureLedger struct {
	root, server, session string
	inventory, steam      modFailureMemo
	gameReports           gameReportOperationLedger
}

func (m modFailureLedger) sameSession(v gameSessionView) bool {
	return m.root == v.runtimeRoot && m.server == v.Server && m.session == v.Session
}

func (a *App) discardModFailureSession(v gameSessionView) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.modFailures.sameSession(v) {
		a.modFailures = modFailureLedger{gameReports: a.modFailures.gameReports}
	}
}

// For a retry with an unchanged operation, use the original report body.
// The service scopes its receipt to both the operation and the submitted
// bytes. A later aggregation retains the original diagnostic context.
func (a *App) rememberModFailure(v gameSessionView, operation string, d *modDiagnosticsReport, now time.Time) ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if v.runtimeRoot != a.runtimeRootLocked() || v.Server != a.config.Server ||
		a.lastLiveBinding != v.Session || a.bindingRetiredLocked(v.Session) {
		return nil, errors.New("the active game changed before the incident was accepted")
	}
	if !a.modFailures.sameSession(v) {
		last := max(a.modFailures.inventory.incident.At, a.modFailures.steam.incident.At)
		if d.Incident.At <= last {
			return nil, errors.New("the incident predates the current game session")
		}
		a.modFailures = modFailureLedger{root: v.runtimeRoot, server: v.Server, session: v.Session,
			gameReports: a.modFailures.gameReports}
	}
	entry := &a.modFailures.inventory
	if d.Incident.Category == "steamInvite" {
		entry = &a.modFailures.steam
	}
	next := *d.Incident
	evidence := modFailureContext{}
	operation = strings.ToLower(operation)
	switch {
	case next.At == entry.incident.At:
		previous := entry.incident
		previous.Count = next.Count
		if next != previous || next.Count < entry.incident.Count {
			return nil, errors.New("the incident changed or arrived out of order")
		}
		if next.Count == entry.incident.Count {
			if entry.operation != operation {
				return nil, errors.New("the incident already has a delivery operation")
			}
			return entry.body, nil
		}
		evidence = entry.context
	case next.At < entry.incident.At:
		return nil, errors.New("a newer incident already superseded this evidence")
	default:
		evidence = a.modFailureContextLocked(v, next.Category, now)
	}
	if entry.operation == operation {
		return nil, errors.New("the incident operation already carried different evidence")
	}
	attachment, _, err := d.attachmentAt(false, now, &evidence, nil, "")
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]string{
		"kind": "bug", "mod": modFailureName, "summary": modFailureSummary, "log": attachment, "screenshot": "",
	})
	if err == nil {
		*entry = modFailureMemo{incident: next, operation: operation, context: evidence, body: body}
	}
	return body, err
}

func (a *App) modFailureContextLocked(v gameSessionView, category string, now time.Time) modFailureContext {
	const unavailable = "unavailable"
	c := modFailureContext{Role: unavailable, Manager: unavailable, DesktopVersion: unavailable, InviteStage: unavailable}
	if modFailureNumericVersion.MatchString(DesktopVersion) {
		c.DesktopVersion = DesktopVersion
	}
	if manager := selectedManager(a.config, a.config.Root); namedManager(manager) && manager != "unknown" {
		c.Manager = manager
	}
	if a.bindings.Session == v.Session && a.currentSteamGameEvidenceLocked(now) {
		switch role := a.lifecycleLocked(now).Role; role {
		case "host", "guest", "solo":
			c.Role = role
		}
	}
	s := a.guestSession
	if category != "steamInvite" || s == nil || s.steam == nil || s.root != a.config.Root ||
		s.steam.native.ID == "" || (s.steam.game != v.Session && s.steam.originalGame != v.Session) ||
		s.steam.heartbeat.After(now) || now.Sub(s.steam.heartbeat) >= steamInvitePollMaxAge {
		return c
	}
	switch phase := s.view.Phase; phase {
	case "steamConfirm":
		c.InviteStage = "confirmation"
	case "steamWaiting", "waiting":
		c.InviteStage = "waiting"
	case "preparing", "reviewing", "syncing", "launching", "joining", "ready", "running", "failed", "ended":
		c.InviteStage = phase
	}
	return c
}

// The caller already checked the running game's binding and holds operations.
// Read consent from that same private or ordinary deployment. A retired binding
// must not carry consent across a restart, even if the folder was reused.
func (a *App) canSendModDiagnostics(ctx context.Context, v gameSessionView) bool {
	if v.runtimeRoot == "" || a.allowGameSend == nil || !a.allowGameSend(v.Server) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	policy, err := readLocalReporting(ctx, v.runtimeRoot)
	a.noteOnce("Mod diagnostics settings unavailable", "warn", "Could not read this game's mod diagnostics preferences.", err != nil)
	if err != nil || !policy.ModDiagnosticsAllowed() {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runtimeRootLocked() == v.runtimeRoot && a.config.Server == v.Server &&
		a.lastLiveBinding == v.Session && !a.bindingRetiredLocked(v.Session) && ctx.Err() == nil
}
