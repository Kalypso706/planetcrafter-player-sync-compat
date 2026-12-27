package desktop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/registry"
)

const (
	addonCatalogueLimit = 4 << 20
	addonDLLLimit       = 64 << 20
	leaseFolder         = "PlayerSync/leases"
	leaseTerm           = 90 * time.Second
)

var safeAddonID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,79}$`)

type addonView struct {
	f7View
	ID                  string `json:"id"`
	Version             string `json:"version"`
	Name                string `json:"name"`
	Target              string `json:"target"`
	Plugin              string `json:"plugin"`
	Notes               string `json:"notes"`
	Upstream            string `json:"upstream"`
	PR                  string `json:"pr"`
	Status              string `json:"status"`
	Reason              string `json:"reason"`
	Verified            bool   `json:"verified"`
	InstallState        string `json:"install_state"`
	VortexListing       string `json:"vortex_listing"`
	VortexSHA256        string `json:"vortex_sha256"`
	ThunderstoreListing string `json:"thunderstore_listing"`
	ThunderstoreSHA256  string `json:"thunderstore_sha256"`
	PluginSHA256        string `json:"plugin_sha256"`
}

func (a *App) fetchAddons(ctx context.Context, server string) ([]registry.Listing, error) {
	base, err := serviceURL(server)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/addons", nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("add-on registry returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, addonCatalogueLimit+1))
	if err != nil || len(raw) > addonCatalogueLimit {
		return nil, errors.New("add-on catalogue exceeds its read limit")
	}
	var entries []registry.Listing
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("invalid add-on catalogue: %w", err)
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		key := e.Addon.ID + "/" + e.Addon.Version
		if seen[key] || !safeAddonID.MatchString(e.Addon.ID) ||
			(e.Status != "active" && e.Status != "revoked" && e.Status != "withdrawn") {
			return nil, errors.New("add-on catalogue has an invalid or duplicate listing")
		}
		seen[key] = true
	}
	return entries, nil
}

func (a *App) refreshAddons(parent context.Context) {
	a.mu.Lock()
	c := a.config.settings
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	listings, err := a.fetchAddons(ctx, c.Server)
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	same := c == a.config.settings
	manager := selectedManager(a.config, c.Root)
	mappings := a.config.Mappings[c.Root]
	a.mu.Unlock()
	if !same {
		return
	}
	if err != nil {
		a.mu.Lock()
		a.addonsProblem = redact(err.Error())
		a.mu.Unlock()
		a.noteOnce("Add-on catalogue refresh failed", "warn", "The add-on registry is unavailable. Existing leases expire if the connection stays offline.", true)
		return
	}
	a.noteOnce("Add-on catalogue refresh failed", "warn", "", false)
	key, _ := publicKey(c.PublicKey)
	digests, inventoryErr := installedAddonDigests(c.Root, listings)
	a.noteOnce("Add-on inventory incomplete", "warn", "Some installed add-ons could not be verified.", inventoryErr != nil)
	views := make([]addonView, 0, len(listings))
	approved := map[string]registry.Addon{}
	ambiguous := map[string]bool{}
	signedIDs := map[string]bool{}
	for _, listing := range listings {
		addon := listing.Addon
		verified := len(key) != 0 && registry.Verify(addon, key) == nil
		v := viewAddon(listing, verified, digests, mappings)
		views = append(views, v)
		if !verified {
			a.noteOnce("Unverified add-on "+addon.ID+" "+addon.Version, "warn", "Add-on signature does not match the configured key", true)
			continue
		}
		a.noteOnce("Unverified add-on "+addon.ID+" "+addon.Version, "warn", "", false)
		if addon.ID == "player-sync" {
			continue
		}
		signedIDs[addon.ID] = true
		if v.Status == "active" && v.InstallState == "installed" && inventoryErr == nil {
			if _, already := approved[addon.ID]; already {
				ambiguous[addon.ID] = true
			}
			approved[addon.ID] = addon
		}
	}
	for id, v := range ambiguous {
		delete(approved, id)
		a.noteOnce("Multiple active leases "+id, "warn", "Multiple active add-ons match one installed target. No lease was issued.", v)
	}
	mayLease := c.Root != "" && manager != "unknown"
	if mayLease {
		err := a.verifySavedManager(c.Root, manager)
		if err == nil && manager == "manual" {
			err = checkManagerEvidence(c.Root)
		}
		mayLease = err == nil
		a.noteOnce("Lease installation selection could not be verified", "warn", "Reopen Settings to confirm the selected installation and manager.", !mayLease)
	}
	if mayLease {
		for id := range signedIDs {
			addon, active := approved[id]
			if active {
				err := writeLease(c.Root, addon, time.Now().UTC().Add(leaseTerm))
				a.noteOnce("Lease renewal failed "+id, "warn", "Could not renew the installed add-on’s lease.", err != nil)
				if err == nil {
					a.mu.Lock()
					a.counters["Addon leases renewed"]++
					a.mu.Unlock()
				}
			} else {
				removed, err := removeLease(c.Root, id)
				a.noteOnce("Lease expiry failed "+id, "warn", "Could not clear the add-on’s lease. It expires automatically.", err != nil)
				if removed {
					a.flag("Addon leases cleared", "info", "Cleared lease for "+id)
				}
			}
		}
	}
	a.mu.Lock()
	a.counters["Add-on catalogue refreshes"]++
	a.addons, a.addonsProblem = views, ""
	a.mu.Unlock()
}

type observedDLL struct {
	path, digest string
}

func viewAddon(l registry.Listing, verified bool, current map[string][]observedDLL, mappings map[string]mapping) addonView {
	p := l.Addon
	v := addonView{
		ID: p.ID, Version: p.Version, Name: p.Name, Target: p.Target, Plugin: p.Plugin, Notes: p.Notes,
		Upstream: p.Upstream, PR: p.PR, Status: l.Status, Reason: l.Reason, Verified: verified,
	}
	if !verified {
		v.InstallState = "blocked"
		v.Reason = "Unable to verify this add-on against the configured key."
		return v
	}
	v.VortexListing, v.ThunderstoreListing = p.VortexListing, p.ThunderstoreListing
	v.VortexSHA256, v.ThunderstoreSHA256, v.PluginSHA256 = p.VortexSHA256, p.ThunderstoreSHA256, p.PluginSHA256
	if l.Status != "active" {
		v.Status, v.InstallState = "revoked", "revoked"
		return v
	}
	installed := current[strings.ToLower(p.Plugin)]
	target := current[strings.ToLower(p.Target)]
	switch {
	case len(installed) > 1 || (p.ID != "player-sync" && len(target) > 1):
		v.InstallState = "blocked"
		v.Reason = "Keep one active copy of each plugin in your mod manager."
	case p.ID != "player-sync" && len(target) == 1 && mappings[target[0].path].Upstream != "" &&
		!strings.EqualFold(p.Upstream, mappings[target[0].path].Upstream):
		v.InstallState = "blocked"
		v.Reason = "The add-on upstream does not match the target DLL’s GitHub mapping."
	case p.ID != "player-sync" && len(target) == 1 && (target[0].digest != p.Before || !strings.HasPrefix(target[0].path, "plugins/")):
		v.InstallState = "updated"
		v.Reason = "The target DLL differs from the supported version. Use the mod manager to review the author’s version."
	case p.ID != "player-sync" && len(target) == 0:
		v.InstallState = "available"
		v.Reason = "The target mod must be installed before this add-on can run."
	case p.ID == "player-sync" && len(installed) == 1 && !strings.HasPrefix(installed[0].path, "plugins/"):
		v.InstallState = "blocked"
		v.Reason = "Reinstall this add-on from its manager package so the DLL loads from the correct folder."
	case len(installed) == 1 && installed[0].digest == p.PluginSHA256:
		v.InstallState = "installed"
	case len(installed) == 1:
		v.InstallState = "updated"
		v.Reason = "An installed companion differs from this registry version."
	default:
		v.InstallState = "available"
	}
	return v
}

func installedAddonDigests(root string, listings []registry.Listing) (map[string][]observedDLL, error) {
	found := make(map[string][]observedDLL)
	if root == "" || len(listings) == 0 {
		return found, nil
	}
	names := make(map[string]bool)
	for _, item := range listings {
		names[strings.ToLower(item.Addon.Target)] = true
		names[strings.ToLower(item.Addon.Plugin)] = true
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return found, err
	}
	defer dir.Close()
	var issues []error
	objects := 0
	for _, start := range []string{"plugins", "patchers"} {
		err := fs.WalkDir(dir.FS(), start, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			objects++
			if objects > 12000 {
				return errors.New("add-on inventory exceeds its scan limit")
			}
			key := strings.ToLower(entry.Name())
			if entry.IsDir() || !names[key] || !strings.EqualFold(filepath.Ext(key), ".dll") {
				return nil
			}
			digest, err := digestInstalled(dir, path, entry)
			if err != nil {
				issues = append(issues, fmt.Errorf("%s: %w", path, err))
			}
			// An unreadable candidate remains in the count and cannot match a digest.
			found[key] = append(found[key], observedDLL{path: path, digest: digest})
			return nil
		})
		if err != nil && !(start == "patchers" && errors.Is(err, os.ErrNotExist)) {
			issues = append(issues, err)
		}
	}
	return found, errors.Join(issues...)
}

func digestInstalled(dir *os.Root, rel string, entry fs.DirEntry) (string, error) {
	if !entry.Type().IsRegular() {
		return "", errors.New("read a regular deployed DLL or use a hard-link deployment")
	}
	f, err := dir.Open(filepath.FromSlash(rel))
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > addonDLLLimit {
		return "", errors.New("deployed DLL is unreadable or too large")
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, addonDLLLimit+1))
	if err != nil || n != info.Size() || n > addonDLLLimit {
		return "", errors.New("deployed DLL changed during verification or exceeds its read limit")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func leaseDir(root string, create bool) (*os.Root, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := verifyDirectory(dir, "PlayerSync", create); err != nil {
		return nil, err
	}
	if err := verifyDirectory(dir, leaseFolder, create); err != nil {
		return nil, err
	}
	return dir.OpenRoot(leaseFolder)
}

func verifyDirectory(root *os.Root, path string, create bool) error {
	info, err := root.Lstat(path)
	if create && errors.Is(err, os.ErrNotExist) {
		err = root.Mkdir(path, 0700)
		if err == nil || errors.Is(err, os.ErrExist) {
			info, err = root.Lstat(path)
		}
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s must be an ordinary directory", path)
	}
	return nil
}

func writeLease(root string, addon registry.Addon, expiry time.Time) error {
	if addon.ID == "player-sync" || !safeAddonID.MatchString(addon.ID) ||
		strings.ContainsAny(addon.Version+addon.Before+addon.PluginSHA256, "\r\n") {
		return errors.New("invalid companion lease")
	}
	dir, err := leaseDir(root, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	name := addon.ID + ".txt"
	file, err := createUnique(dir, ".lease-", ".tmp")
	if err != nil {
		return err
	}
	tmp := filepath.Base(file.Name())
	defer dir.Remove(tmp)
	_, err = fmt.Fprintf(file, "%s\n%s\n%s\n%d\n", addon.Version, addon.Before, addon.PluginSHA256, expiry.Unix())
	if err == nil {
		err = file.Sync()
	}
	cerr := file.Close()
	if err != nil || cerr != nil {
		return errors.Join(err, cerr)
	}
	return dir.Rename(tmp, name)
}

func removeLease(root, id string) (bool, error) {
	if id == "player-sync" || !safeAddonID.MatchString(id) {
		return false, errors.New("invalid companion lease ID")
	}
	dir, err := leaseDir(root, false)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer dir.Close()
	err = dir.Remove(id + ".txt")
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
