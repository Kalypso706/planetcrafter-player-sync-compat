package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/repair"
	"planetcrafter-player-sync/internal/suggestions"
)

const (
	suggestionsCheckTimeout = 8 * time.Second
	suggestionsPollInterval = 20 * time.Second
)

type suggestionSelection struct {
	root, manager, server, publicKey string
	deployment                       uint64
}

type suggestionRow struct {
	suggestions.Offer
	Key       string `json:"key"`
	State     string `json:"state"`
	Notes     string `json:"notes,omitempty"`
	Pull      string `json:"pull_request,omitempty"`
	Undoable  bool   `json:"undoable,omitempty"`
	Installed bool   `json:"-"`
}

type suggestionsView struct {
	Status     string                   `json:"status"`
	LaunchHold string                   `json:"launch_hold"`
	Pending    int                      `json:"pending"`
	Rows       []suggestionRow          `json:"rows,omitempty"`
	Deployment suggestionDeploymentView `json:"deployment"`
}

// The worker acquires a.mu only to read the selection or publish a snapshot.
// The same verified snapshot drives the UI, invite gate and plugin notice.
type desktopSuggestions struct {
	started    time.Time
	selection  suggestionSelection
	scope      string
	checked    bool
	status     string
	rows       []suggestionRow
	refresh    chan struct{}
	epoch      uint64
	deployment *suggestionDeployment
}

func (a *App) suggestionSelectionLocked() suggestionSelection {
	return suggestionSelection{a.config.Root, selectedManager(a.config, a.config.Root), a.config.Server, a.config.PublicKey, a.managerFollow.generation}
}

func (a *App) startSuggestions(ctx context.Context) {
	a.mu.Lock()
	a.suggestions.started = time.Now()
	a.suggestions.refresh = make(chan struct{}, 1)
	refresh := a.suggestions.refresh
	a.mu.Unlock()
	go a.watchSuggestions(ctx, refresh)
}

func (a *App) requestSuggestionsRefresh() {
	a.mu.Lock()
	refresh := a.suggestions.refresh
	a.mu.Unlock()
	select {
	case refresh <- struct{}{}:
	default:
	}
}

func (a *App) invalidateSuggestionsLocked() {
	s := &a.suggestions
	if s.refresh == nil {
		return
	}
	s.started, s.checked = time.Now(), false
	s.selection, s.scope, s.rows = suggestionSelection{}, "", nil
	s.epoch++
	select {
	case s.refresh <- struct{}{}:
	default:
	}
}

func (a *App) watchSuggestions(ctx context.Context, refresh <-chan struct{}) {
	ticker := time.NewTicker(suggestionsPollInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		a.refreshSuggestions(ctx)
		select {
		case <-ctx.Done():
			return
		case <-refresh:
		case <-ticker.C:
		}
	}
}

func (a *App) suggestionsCheckingLocked(now time.Time) bool {
	s := a.suggestions
	return a.config.Root != "" && !s.checked && !s.started.IsZero() && now.Before(s.started.Add(suggestionsCheckTimeout))
}

func (a *App) suggestionsPendingLocked() int {
	if a.suggestions.selection != a.suggestionSelectionLocked() {
		return 0
	}
	count := 0
	for _, row := range a.suggestions.rows {
		if row.State == "pending" || row.State == "accepted" {
			count++
		}
	}
	return count
}

func (a *App) suggestionsRevisionLocked() string {
	if a.suggestionsPendingLocked() == 0 {
		return ""
	}
	keys := make([]string, 0, len(a.suggestions.rows))
	for _, row := range a.suggestions.rows {
		if row.State == "pending" || row.State == "accepted" {
			keys = append(keys, row.Key)
		}
	}
	sort.Strings(keys)
	return setupDigest([]byte(strings.Join(keys, "\x00")))
}

func (a *App) suggestionsGate() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.suggestionWorkflowBlockedLocked("Game launches", time.Now())
}

func (a *App) suggestionsViewLocked() suggestionsView {
	s := &a.suggestions
	view := suggestionsView{LaunchHold: a.suggestionLaunchHoldLocked()}
	if job := s.deployment; job != nil &&
		(job.view.Status == "deploying" || (job.selection == s.selection && job.scope == s.scope)) {
		view.Deployment = job.view
	}
	if a.suggestionsCheckingLocked(time.Now()) {
		view.Status = "checking"
		return view
	}
	if a.config.Root == "" {
		view.Status = "unselected"
		return view
	}
	if s.selection != a.suggestionSelectionLocked() {
		view.Status = "waiting"
		return view
	}
	view.Status, view.Pending = s.status, a.suggestionsPendingLocked()
	view.Rows = append([]suggestionRow(nil), s.rows...)
	return view
}

func (a *App) suggestionScope(selection suggestionSelection) (string, error) {
	library, _, err := loadPackLibrary(a.dir)
	if err != nil {
		return "", err
	}
	var profile string
	if active := library.Activations[selection.root].Active; active != nil {
		profile = active.ID
	}
	identity := []string{selection.root, selection.manager, profile}
	if selection.manager == "vortex" {
		active, view := currentVortexProfileGame(filepath.Dir(selection.root))
		if view.Fresh && active.Instance != "" && active.ActiveID != "" {
			identity = append(identity, active.Instance, active.ActiveID)
		}
	}
	return setupDigest([]byte(strings.Join(identity, "\x00"))), nil
}

func suggestionKey(scope string, offer suggestions.Offer) string {
	return setupDigest([]byte(strings.Join([]string{scope, offer.Kind, offer.ID, offer.Version, offer.SHA256}, "\x00")))
}

func (a *App) refreshSuggestions(parent context.Context) {
	a.mu.Lock()
	selection := a.suggestionSelectionLocked()
	epoch := a.suggestions.epoch
	a.mu.Unlock()
	if selection.root == "" || !namedManager(selection.manager) {
		return
	}
	ctx, cancel := context.WithTimeout(parent, suggestionsCheckTimeout)
	defer cancel()

	scope, err := a.suggestionScope(selection)
	if err != nil {
		a.publishSuggestions(selection, "", nil, "scope-error", 0, epoch)
		return
	}
	offers, err := a.fetchSuggestions(ctx, selection.server)
	if err != nil {
		a.publishSuggestions(selection, scope, nil, "offline", 0, epoch)
		return
	}
	rows, dropped, err := a.reviewSuggestions(ctx, selection, scope, offers)
	if err != nil {
		a.publishSuggestions(selection, scope, nil, "inventory-error", dropped, epoch)
		return
	}
	a.publishSuggestions(selection, scope, rows, "ready", dropped, epoch)
}

func (a *App) fetchSuggestions(ctx context.Context, address string) ([]suggestions.Offer, error) {
	base, err := serviceURL(address)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/suggestions", nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("suggestions service returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, suggestions.MaxResponseBytes+1))
	if err != nil || len(data) > suggestions.MaxResponseBytes {
		return nil, errors.New("suggestions response exceeds its read limit")
	}
	var offers []suggestions.Offer
	if err := json.Unmarshal(data, &offers); err != nil || offers == nil || len(offers) > suggestions.MaxOffers {
		return nil, errors.New("invalid suggestions response")
	}
	return offers, nil
}

func (a *App) reviewSuggestions(ctx context.Context, selection suggestionSelection, scope string, offers []suggestions.Offer) ([]suggestionRow, int, error) {
	targets := make(map[string]bool, len(offers))
	havePatches := false
	for _, offer := range offers {
		if offer.Validate() != nil {
			continue
		}
		targets[suggestionPluginID(offer)] = true
		havePatches = havePatches || offer.Kind == suggestions.KindPatch
	}
	key, keyErr := publicKey(selection.publicKey)
	patches := make(map[suggestions.Offer]repair.Patch)
	retirement := selection.manager == "manual" && hasSuggestedRepairJournal(selection.root)
	if (havePatches || retirement) && keyErr == nil {
		catalogueContext, cancel := context.WithTimeout(ctx, 3*time.Second)
		items, err := a.fetchCatalogue(catalogueContext, selection.server)
		cancel()
		a.noteOnce("Suggested repair retirement catalogue", "warn", "Could not check locally applied repairs for revocation.", retirement && err != nil)
		if err == nil {
			if retirement {
				a.retireSuggestedRepairs(ctx, selection, scope, items, key)
			}
			for _, item := range items {
				if item.Status != "active" {
					continue
				}
				pref, err := suggestions.Patch(item.Patch)
				if err == nil {
					patches[pref] = item.Patch
				}
			}
		}
	}
	if len(targets) == 0 {
		return []suggestionRow{}, len(offers), nil
	}
	actual, err := scanModpackWithLinks(selection.root, targets, allowVortexRead(selection.manager))
	if err != nil {
		return nil, len(offers), err
	}
	rows := make([]suggestionRow, 0, len(offers))
	seen := make(map[suggestions.Offer]bool, len(offers))
	dropped := 0
	for _, offer := range offers {
		if offer.Validate() != nil || seen[offer] {
			dropped++
			continue
		}
		seen[offer] = true
		entry := actual.files[suggestionPluginID(offer)]
		row := suggestionRow{Offer: offer, Key: suggestionKey(scope, offer),
			Installed: !actual.incomplete && entry.copies == 1 && entry.digest == offer.SHA256}
		if offer.Kind == suggestions.KindPatch {
			patch, ok := patches[offer]
			if !ok || repair.Verify(patch, key) != nil {
				dropped++
				continue
			}
			if actual.incomplete || !entry.verifiedRead() || (entry.digest != patch.Before && !row.Installed) {
				continue
			}
			row.Notes, row.Pull = redact(patch.Notes), suggestionPullRequest(patch.PR)
			row.Undoable = row.Installed && selection.manager == "manual" &&
				repair.MatchingReceipt(selection.root, filepath.FromSlash(entry.path), patch, key)
		}
		rows = append(rows, row)
	}
	return rows, dropped, ctx.Err()
}

func suggestionPluginID(offer suggestions.Offer) string {
	if offer.Kind == suggestions.KindPatch {
		return modpackID(offer.Name)
	}
	return offer.ID
}

func suggestionPullRequest(raw string) string {
	const origin = "https://github.com"
	if strings.HasPrefix(raw, origin) && prPath.MatchString(strings.TrimPrefix(raw, origin)) {
		return raw
	}
	return ""
}

func (a *App) publishSuggestions(selection suggestionSelection, scope string, rows []suggestionRow, status string, dropped int, epoch uint64) {
	a.suggestionsMu.Lock()
	defer a.suggestionsMu.Unlock()
	decisions, err := readSuggestionDecisions(a.dir)
	if err != nil {
		status = "decision-error"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if selection != a.suggestionSelectionLocked() || epoch != a.suggestions.epoch {
		a.counters["Suggestion checks superseded"]++
		return
	}
	s := &a.suggestions
	s.checked = true
	a.counters["Suggestion checks"]++
	if dropped > 0 {
		a.counters["Suggestion entries rejected"] += uint64(dropped)
	}
	if status != "ready" {
		a.counters["Suggestion check failures"]++
		if status != s.status {
			a.record(event{time.Now().UTC(), "warn", "Player Sync", "The current suggestions could not be fully checked."})
		}
		if s.selection == selection && s.scope == scope && rows == nil {
			rows = s.rows
		}
	}
	s.selection, s.scope, s.status = selection, scope, status
	s.rows = applySuggestionDecisions(rows, decisions, time.Now())
}
