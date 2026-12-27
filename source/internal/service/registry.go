package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"time"

	"planetcrafter-player-sync/internal/registry"
)

const registryURL = "https://raw.githubusercontent.com/supere989/planetcrafter-player-sync/main/registry/index.json"

const maxRegistryBytes = 2 << 20
const maxRegistryEntries = 256

type addonVersion struct {
	id, version string
}

func versionOf(a registry.Addon) addonVersion { return addonVersion{a.ID, a.Version} }

func (s *Service) addons(w http.ResponseWriter, r *http.Request) {
	rows := []registry.Listing{}
	if len(s.options.PublicKey) != 0 {
		s.mu.Lock()
		rows = append(rows, s.state.Addons...)
		s.mu.Unlock()
	}
	respond(w, http.StatusOK, rows)
}

func (s *Service) fetchAddons(ctx context.Context) (map[addonVersion]registry.Addon, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, registryURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("registry index returned HTTP %d", res.StatusCode)
	}
	limited := &io.LimitedReader{R: res.Body, N: maxRegistryBytes + 1}
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	var all []registry.Addon
	if err := dec.Decode(&all); err != nil {
		return nil, fmt.Errorf("read registry index: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) || limited.N == 0 || all == nil || len(all) > maxRegistryEntries {
		return nil, errors.New("invalid or oversized registry index")
	}
	items := make(map[addonVersion]registry.Addon, len(all))
	for _, addon := range all {
		if err := registry.Verify(addon, s.options.PublicKey); err != nil {
			return nil, fmt.Errorf("registry add-on failed verification: %w", err)
		}
		v := versionOf(addon)
		if _, exists := items[v]; exists {
			return nil, errors.New("duplicate add-on ID and version in registry")
		}
		items[v] = addon
	}
	return items, nil
}

func (s *Service) reconcileAddons(entries map[addonVersion]registry.Addon, merged map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	rows := append([]registry.Listing(nil), next.Addons...)
	known := make(map[addonVersion]bool, len(rows))
	transitions := 0
	for i, row := range rows {
		version := versionOf(row.Addon)
		known[version] = true
		entry, present := entries[version]
		if present && entry.Signature != row.Addon.Signature {
			return fmt.Errorf("registry entry %s %s changed without a version bump", version.id, version.version)
		}
		if row.Status == "revoked" {
			continue
		}
		switch {
		case merged[row.Addon.PR]:
			rows[i].Status = "revoked"
			rows[i].Reason = "The upstream pull request merged. Use the author's release when available."
		case !present:
			rows[i].Status = "revoked"
			rows[i].Reason = "This add-on version was removed from the signed registry."
		default:
			continue
		}
		transitions++
	}
	for version, addon := range entries {
		if known[version] {
			continue
		}
		row := registry.Listing{Addon: addon, Status: "active", Reason: "Verified add-on"}
		if merged[addon.PR] {
			row.Status = "revoked"
			row.Reason = "The upstream pull request merged. Use the author's release when available."
		}
		rows = append(rows, row)
		transitions++
	}
	if transitions == 0 {
		return nil
	}
	slices.SortFunc(rows, func(a, b registry.Listing) int {
		aa, bb := versionOf(a.Addon), versionOf(b.Addon)
		switch {
		case aa.id < bb.id || aa.id == bb.id && aa.version < bb.version:
			return -1
		case aa != bb:
			return 1
		default:
			return 0
		}
	})
	next.Addons = rows
	if err := s.saveLocked(next, true); err != nil {
		s.failedWrites.Add(1)
		return err
	}
	s.registryTransitions.Add(uint64(transitions))
	log.Printf("event=registry_updated transitions=%d versions=%d", transitions, len(rows))
	return nil
}

func (s *Service) refreshAddons(ctx context.Context) error {
	s.registryChecks.Add(1)
	entries, err := s.fetchAddons(ctx)
	if err != nil {
		return err
	}
	merged := make(map[string]bool)
	s.mu.Lock()
	withdrawn := make(map[addonVersion]bool)
	for _, row := range s.state.Addons {
		if row.Status == "revoked" {
			withdrawn[versionOf(row.Addon)] = true
		}
	}
	s.mu.Unlock()
	for version, addon := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if addon.PR == "" || withdrawn[version] {
			continue
		}
		if _, checked := merged[addon.PR]; !checked {
			at, err := s.checkPR(ctx, addon.Upstream, addon.PR)
			merged[addon.PR] = err == nil && at != nil
		}
	}
	if err := s.reconcileAddons(entries, merged); err != nil {
		return err
	}
	s.registryLastSuccess.Store(time.Now().Unix())
	return nil
}

func (s *Service) MonitorRegistry(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := s.refreshAddons(ctx); err != nil && ctx.Err() == nil {
			s.registryErrors.Add(1)
			log.Printf("event=registry_refresh_failed error=%v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
