package desktop

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/repair"
)

var repoID = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9_.-]{1,100}$`)
var prPath = regexp.MustCompile(`^/([A-Za-z0-9-]{1,39}/[A-Za-z0-9_.-]{1,100})/pull/[1-9][0-9]*$`)

func repoName(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if strings.HasPrefix(raw, "https://github.com/") {
		raw = strings.TrimSuffix(strings.TrimPrefix(raw, "https://github.com/"), "/")
	}
	if !repoID.MatchString(raw) || strings.HasSuffix(raw, "/.") || strings.HasSuffix(raw, "/..") {
		return "", errors.New("enter a GitHub repository as owner/name or its HTTPS URL")
	}
	return strings.ToLower(raw), nil
}

func patchMatchesMapping(p repair.Patch, m mod) bool {
	if !strings.EqualFold(p.Mod, filepath.Base(m.Path)) {
		return false
	}
	if m.Upstream == "" {
		return true
	}
	u, err := url.Parse(p.PR)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	parts := prPath.FindStringSubmatch(u.Path)
	return len(parts) == 2 && strings.EqualFold(parts[1], m.Upstream)
}

func (a *App) syncCatalogue(ctx context.Context) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		a.refreshCatalogue(ctx)
		a.refreshAddons(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-a.refresh:
		}
	}
}

func (a *App) refreshCatalogue(parent context.Context) {
	a.mu.Lock()
	configured := a.config.settings
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	items, err := a.fetchCatalogue(ctx, configured.Server)
	a.mu.Lock()
	if a.config.settings != configured {
		a.mu.Unlock()
		return
	}
	a.connected = err == nil
	if err == nil {
		previous := a.problem
		a.problem = ""
		a.catalogue = items
		a.lastRefresh = time.Now()
		a.counters["Catalogue refreshes"]++
		if previous != "" {
			a.record(event{time.Now().UTC(), "info", "Player Sync", "Connected to the repair service"})
		}
	} else {
		msg := redact(err.Error())
		if a.problem != msg {
			a.record(event{time.Now().UTC(), "warn", "Player Sync", msg})
		}
		a.problem = msg
		a.counters["Catalogue refresh failures"]++
	}
	a.mu.Unlock()
}

func (a *App) fetchCatalogue(ctx context.Context, address string) ([]catalogueItem, error) {
	base, err := serviceURL(address)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/patches", nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach repair service: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("repair service returned HTTP %d", resp.StatusCode)
	}
	var items []catalogueItem
	d := json.NewDecoder(io.LimitReader(resp.Body, 96<<20))
	if err := d.Decode(&items); err != nil {
		return nil, fmt.Errorf("invalid repair catalogue: %w", err)
	}
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("repair catalogue contains trailing data")
	}
	ids := map[string]bool{}
	for _, item := range items {
		if (item.Status != "active" && item.Status != "revoked") || item.Patch.ID == "" || ids[item.Patch.ID] {
			return nil, errors.New("repair catalogue contains an invalid or duplicate entry")
		}
		ids[item.Patch.ID] = true
	}
	return items, nil
}

func (a *App) watchEvents(ctx context.Context) {
	for ctx.Err() == nil {
		a.mu.Lock()
		server := a.config.Server
		a.mu.Unlock()
		a.streamEvents(ctx, server)
		select {
		case <-ctx.Done():
			return
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func (a *App) streamEvents(ctx context.Context, addr string) {
	base, err := serviceURL(addr)
	if err != nil {
		return
	}
	streamCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, base+"/api/events", nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := a.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return
	}
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		a.mu.Lock()
		same := addr == a.config.Server
		a.mu.Unlock()
		if !same {
			return
		}
		if strings.TrimSpace(scanner.Text()) == "event: catalogue" {
			a.signalRefresh()
		}
	}
}

func (a *App) signalRefresh() {
	select {
	case a.refresh <- struct{}{}:
	default:
	}
}

func (a *App) updateRepairs(ctx context.Context) {
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	c, items, connected, running := a.config.settings, a.catalogue, a.connected, a.gameOpen
	mods := append([]mod(nil), a.mods...)
	a.mu.Unlock()
	key, err := publicKey(c.PublicKey)
	if err != nil {
		key = nil
	}
	installed := make(map[string]repair.Installed)
	if c.Root != "" {
		rs, err := repair.List(c.Root)
		a.noteOnce("Local repair journal", "warn", "The local repair journal could not be read", err != nil)
		for _, r := range rs {
			installed[r.ID] = r
		}
	}
	views := make([]repairView, 0, len(items))
	for _, item := range items {
		p, status, reason := item.Patch, item.Status, item.Reason
		r, applied := installed[p.ID]
		found := false
		for _, m := range mods {
			if patchMatchesMapping(p, m) {
				found = true
				break
			}
		}
		if !found && !applied {
			continue
		}
		v := repairView{ID: p.ID, Mod: p.Mod, Version: p.Version, Notes: p.Notes, PR: p.PR, Status: status, Reason: reason, Installed: r.State}
		// Use a cached verified catalogue for display only when the service is offline.
		v.Verified = len(key) != 0 && repair.Verify(p, key) == nil
		a.noteOnce("Unverified repair "+p.ID, "warn", "Repair signature is unavailable or does not match the configured key", !v.Verified)
		if status == "revoked" && applied && v.Verified && connected {
			switch {
			case a.legacyAllowed(c.Root) != nil:
				v.Reason += " The installation is managed or read-only. Review the repair in your mod manager."
				a.noteOnce("Legacy retirement blocked "+p.ID, "warn", v.Reason, true)
			case running:
				v.Reason += " Waiting for the game to exit."
			case r.State == "conflict":
				v.Reason += " Installed bytes have changed. Review the author’s update."
			default:
				if err := a.undo(ctx, c.Root, r.ID); err != nil {
					v.Reason += " Could not undo: " + redact(err.Error())
					a.noteOnce("Retirement blocked "+p.ID, "warn", v.Reason, true)
				} else {
					v.Installed = ""
					a.flag("Repairs retired", "info", fmt.Sprintf("Retired the community repair for %s", p.Mod))
				}
			}
		}
		delete(installed, p.ID)
		views = append(views, v)
	}
	for _, r := range installed {
		views = append(views, repairView{ID: r.ID, Mod: r.Mod, Version: r.Version, Status: "local", Installed: r.State,
			Reason: "This repair is recorded locally."})
	}
	a.mu.Lock()
	a.repairs = views
	a.mu.Unlock()
}
