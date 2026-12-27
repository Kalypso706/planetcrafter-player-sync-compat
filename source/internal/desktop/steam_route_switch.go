package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var errSteamRouteReceipt = errors.New("The saved Steam route could not be verified.")

// Keep the exact receipt bytes for compare-and-swap. The INI digest chooses
// the authoritative root if the last switch stopped between its two writes.
func readSteamRouteReceiptRecord(ctx context.Context, app *os.Root, game string) (steamRouteReceipt, []byte, bool, error) {
	name := steamRouteReceiptName(game)
	info, err := app.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return steamRouteReceipt{}, nil, false, nil
	}
	if err != nil || info.Size() <= 0 || info.Size() > steamRouteReceiptLimit {
		return steamRouteReceipt{}, nil, true, errSteamRouteReceipt
	}
	raw, present, err := readProvisionFile(ctx, app, name)
	if err != nil || !present || int64(len(raw)) != info.Size() {
		return steamRouteReceipt{}, nil, true, errSteamRouteReceipt
	}
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})))
	decoder.DisallowUnknownFields()
	var receipt steamRouteReceipt
	if decoder.Decode(&receipt) != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) ||
		!modpackSHA256Pattern.MatchString(receipt.Before) ||
		!modpackSHA256Pattern.MatchString(receipt.After) || !modpackSHA256Pattern.MatchString(receipt.RootHash) ||
		steamRouteManagerName(receipt.manager()) == "" ||
		!doorstopBoolean(receipt.Enabled) || !defaultDoorstopTarget(receipt.Target) || receipt.Before == receipt.After ||
		!receipt.validPending() {
		return steamRouteReceipt{}, nil, true, errSteamRouteReceipt
	}
	return receipt, raw, true, nil
}

func (r steamRouteReceipt) validPending() bool {
	if r.PendingRootHash == "" && r.PendingAfter == "" {
		return true
	}
	return modpackSHA256Pattern.MatchString(r.PendingRootHash) && modpackSHA256Pattern.MatchString(r.PendingAfter) &&
		r.PendingRootHash != r.RootHash && r.PendingAfter != r.After && r.PendingAfter != r.Before
}

func (r steamRouteReceipt) effective(digest string) steamRouteReceipt {
	if r.PendingAfter != "" && digest == r.PendingAfter {
		r.RootHash, r.After = r.PendingRootHash, r.PendingAfter
	}
	r.PendingRootHash, r.PendingAfter = "", ""
	return r
}

func steamRoutePriorProfile(target, platform, rootHash string) (string, bool) {
	if platform == "linux" {
		if !strings.HasPrefix(target, "Z:") {
			return "", false
		}
		target = strings.TrimPrefix(target, "Z:")
	}
	assembly := filepath.FromSlash(strings.ReplaceAll(target, "\\", "/"))
	root := filepath.Dir(filepath.Dir(assembly))
	if !filepath.IsAbs(root) || !safeSteamLaunchArgument(root) ||
		!strings.EqualFold(filepath.Base(root), "BepInEx") ||
		assembly != filepath.Join(root, "core", "BepInEx.Preloader.dll") ||
		setupDigest([]byte(steamPathKey(root))) != rootHash {
		return "", false
	}
	profile := filepath.Dir(root)
	if !strings.EqualFold(filepath.Base(filepath.Dir(profile)), "profiles") ||
		!strings.EqualFold(filepath.Base(filepath.Dir(filepath.Dir(profile))), "ThePlanetCrafter") ||
		!r2ValidProfileFolder(filepath.Base(profile)) {
		return "", false
	}
	return filepath.Base(profile), true
}

func prepareSteamRouteSwitch(ctx context.Context, plan *steamRoutePlan, steam, platform, owner string,
	readManager managerSelectionReader) bool {
	if plan.manager != plan.receipt.manager() || steamRouteManagerName(plan.manager) == "" ||
		!strings.EqualFold(plan.options.enabled.text, "true") ||
		plan.receipt.RootHash == setupDigest([]byte(steamPathKey(plan.root))) {
		return false
	}
	prior, ok := steamRoutePriorProfile(plan.options.target.text, platform, plan.receipt.RootHash)
	if !ok {
		return false
	}
	target, err := checkedSteamRouteTarget(steam, plan.root, plan.manager, platform)
	if err != nil || sameDoorstopTarget(plan.options.target.text, target) ||
		!compatibleLaunchBridge(inspectSetup(plan.root, plan.manager, owner)) {
		return false
	}
	selection, err := readManager(ctx, plan.root, plan.manager)
	if err != nil || selection.Status != managerSelectionReady || selection.Root != plan.root ||
		selection.Manager != plan.manager || !modpackSHA256Pattern.MatchString(selection.Selection) ||
		!r2ValidProfileFolder(selection.Name) || selection.Name != filepath.Base(filepath.Dir(selection.Root)) {
		return false
	}
	plan.target, plan.selection = target, selection.Selection
	plan.CurrentProfile, plan.SelectedProfile, plan.Manager = prior, selection.Name, plan.manager
	return true
}
