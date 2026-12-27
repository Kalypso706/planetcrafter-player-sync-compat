package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	steamOptionsDataDir = "steam-options"
	steamOptionsLimit   = 8 << 20
)

var errSteamOptionsBusy = errors.New("Steam or Planet Crafter is running")

type steamOptionsView struct {
	State      string `json:"state"`
	Message    string `json:"message"`
	Available  bool   `json:"available"`
	Options    string `json:"options"`
	CanRestore bool   `json:"can_restore"`
	CanEnable  bool   `json:"can_enable"`
}

type steamOptionsAction struct {
	kind, account string
}

// App.mu protects the worker's status and one queued change.
type steamOptionsSetup struct {
	view    steamOptionsView
	account string
	action  steamOptionsAction
	wake    chan struct{}
}

type steamOptionsDeps struct {
	discover func(context.Context) (string, error)
	steam    func(context.Context) (bool, error)
	game     func(context.Context) (bool, error)
	allowed  func() bool
}

type steamOptionsReceipt struct {
	State       string `json:"state"`
	Value       string `json:"value"`
	OriginalKey bool   `json:"original_key"`
}

func newSteamOptionsView(state, message, options string) steamOptionsView {
	return steamOptionsView{State: state, Message: message, Options: options, Available: options != ""}
}

func (a *App) startSteamOptionsSetup(ctx context.Context) {
	a.mu.Lock()
	if a.steamOptions.wake != nil {
		a.mu.Unlock()
		return
	}
	wake := make(chan struct{}, 1)
	a.steamOptions.wake = wake
	a.steamOptions.view = newSteamOptionsView("checking", "Checking Steam launch setup.", "")
	a.mu.Unlock()
	go a.watchSteamOptionsSetup(ctx, wake)
}

func (a *App) watchSteamOptionsSetup(ctx context.Context, wake <-chan struct{}) {
	deps := steamOptionsDeps{
		discover: func(ctx context.Context) (string, error) {
			_, launcher, err := findInstalledSteamGame(ctx, nativeSteamRoots(), "", runtime.GOOS)
			return filepath.Dir(launcher), err
		},
		steam: steamSetupProcessRunning, game: a.launchGameRunning, allowed: a.desktopProvisionAllowed,
	}
	tick := time.NewTicker(4 * time.Second)
	defer tick.Stop()
	var options string
	for ctx.Err() == nil {
		a.mu.Lock()
		request := a.steamOptions.action
		a.counters["Steam launch setup checks"]++
		a.mu.Unlock()
		var view steamOptionsView
		var account string
		switch {
		case !deps.allowed():
			view = newSteamOptionsView("checking", "Waiting for the Player Sync update to finish before setting up Steam.", options)
		default:
			if options == "" {
				var err error
				options, err = installSteamHelpers(ctx, a.dir)
				if err != nil {
					options = ""
				}
			}
			if options == "" {
				view = newSteamOptionsView("unavailable", "Player Sync’s Steam helper could not be prepared.", options)
			} else {
				view, account = a.reconcileSteamOptions(ctx, deps, options, request)
			}
		}
		a.updateSteamOptionsView(view, account, request)
		switch view.State {
		case "ready", "disabled", "custom":
			tick.Reset(15 * time.Second)
		default:
			tick.Reset(4 * time.Second)
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		case <-wake:
		}
	}
	a.mu.Lock()
	a.steamOptions.wake = nil
	a.steamOptions.action = steamOptionsAction{}
	a.steamOptions.view = newSteamOptionsView("unavailable", "Steam setup is paused until Player Sync starts.", options)
	a.mu.Unlock()
}

func (a *App) updateSteamOptionsView(view steamOptionsView, account string, request steamOptionsAction) {
	a.mu.Lock()
	defer a.mu.Unlock()
	setup := &a.steamOptions
	if view.State == "waiting" && account == "" {
		account = setup.account
		view.CanRestore, view.CanEnable = setup.view.CanRestore, setup.view.CanEnable
	}
	if setup.action == request && view.State != "waiting" && view.State != "checking" {
		setup.action = steamOptionsAction{}
	}
	if setup.action.kind != "" {
		view.CanRestore, view.CanEnable = false, false
	}
	if setup.view.State != view.State || setup.view.Message != view.Message {
		level := "info"
		if view.State == "error" || view.State == "unavailable" {
			level = "warn"
		}
		a.counters["Steam launch setup "+view.State]++
		a.record(event{time.Now().UTC(), level, "Player Sync", view.Message})
	}
	setup.view, setup.account = view, account
}

func (d steamOptionsDeps) stopped(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !d.allowed() {
		return errSteamOptionsBusy
	}
	open, err := d.steam(ctx)
	if err != nil {
		return err
	}
	if open {
		return errSteamOptionsBusy
	}
	open, err = d.game(ctx)
	if err != nil {
		return err
	}
	if open {
		return errSteamOptionsBusy
	}
	return ctx.Err()
}

func (a *App) reconcileSteamOptions(ctx context.Context, d steamOptionsDeps, options string, request steamOptionsAction) (steamOptionsView, string) {
	view := func(state, msg string) steamOptionsView { return newSteamOptionsView(state, msg, options) }
	waiting := view("waiting", "Exit Steam and Planet Crafter when convenient. Player Sync will finish Steam setup automatically.")
	failed := view("error", "Steam launch options could not be safely updated. Player Sync will check again.")
	steamPath, err := d.discover(ctx)
	if err != nil {
		return view("unavailable", "Player Sync could not select one native Steam installation of Planet Crafter."), ""
	}
	steam, err := os.OpenRoot(steamPath)
	if err != nil {
		return failed, ""
	}
	defer steam.Close()
	account, err := steamSetupAccount(ctx, steam)
	if err != nil {
		return view("unavailable", "Player Sync could not identify one Steam account. Sign in to Steam, then exit it to finish setup."), ""
	}
	accountKey := syncDigest([]byte(steamPathKey(steamPath) + "\x00" + account))
	if request.kind != "" && request.account != accountKey {
		return view("error", "The Steam account changed before the requested action. Try again with the selected account."), accountKey
	}
	directory := path.Join("userdata", account, "config")
	if verifySessionFolders(steam, directory) != nil {
		return view("unavailable", "The active Steam account has no readable launch settings."), accountKey
	}
	config, err := steam.OpenRoot(directory)
	if err != nil {
		return failed, accountKey
	}
	defer config.Close()
	before, info, err := readSteamOptionsFile(ctx, config, "localconfig.vdf", steamOptionsLimit)
	if err != nil || info == nil {
		return view("unavailable", "The active Steam account has no readable launch settings."), accountKey
	}
	value, present, err := inspectSteamOption(before)
	if err != nil {
		return failed, accountKey
	}

	app, err := a.privateSessionDir(steamOptionsDataDir, true)
	if err != nil {
		return failed, accountKey
	}
	defer app.Close()
	receiptName := accountKey + ".json"
	receipt, old, err := readSteamOptionsReceipt(ctx, app, receiptName)
	if err != nil {
		return failed, accountKey
	}
	owned := receipt.Value != "" && receipt.Value == value && present
	settled := func(canRestore bool) steamOptionsView {
		switch {
		case value == options:
			out := view("ready", "Steam invitations will use Player Sync.")
			out.CanRestore = canRestore
			return out
		case value != "":
			out := view("custom", "Planet Crafter has existing Steam launch options. Player Sync left them in place.")
			out.CanRestore = canRestore
			return out
		default:
			out := view("disabled", "Player Sync’s Steam launch options are disabled.")
			out.CanEnable = true
			return out
		}
	}

	save := func(next steamOptionsReceipt) error {
		data, err := json.Marshal(next)
		if err == nil {
			err = persistSteamOptionsReceipt(ctx, app, receiptName, old, data)
		}
		if err == nil {
			old, receipt = data, next
		}
		return err
	}
	if receipt.State == "installing" || receipt.State == "owned" && !owned || receipt.State == "restoring" && !owned {
		if err := d.stopped(ctx); err != nil {
			if !errors.Is(err, errSteamOptionsBusy) {
				return failed, accountKey
			}
			if request.kind == "enable" && value == "" || request.kind == "restore" && owned {
				return waiting, accountKey
			}
			return settled(owned), accountKey
		}
		receipt.State = "disabled"
		if owned {
			receipt.State = "owned"
		}
		if err := save(receipt); err != nil {
			return failed, accountKey
		}
	}

	restore := owned && (receipt.State == "restoring" || receipt.State == "owned" && request.kind == "restore")
	install := value == "" && (receipt.State == "" || receipt.State == "disabled" && request.kind == "enable")
	if !restore && !install {
		return settled(owned && receipt.State == "owned"), accountKey
	}
	if err := d.stopped(ctx); err != nil {
		if errors.Is(err, errSteamOptionsBusy) {
			return waiting, accountKey
		}
		return failed, accountKey
	}

	var pending, finished steamOptionsReceipt
	var next []byte
	if restore {
		pending = receipt
		pending.State = "restoring"
		finished = receipt
		finished.State = "disabled"
		next, err = editSteamOption(before, "", !receipt.OriginalKey)
	} else {
		pending = steamOptionsReceipt{State: "installing", Value: options, OriginalKey: present}
		finished = pending
		finished.State = "owned"
		next, err = editSteamOption(before, options, false)
	}
	if err != nil || bytes.Equal(before, next) {
		return failed, accountKey
	}
	prior := old
	if err := save(pending); err != nil {
		return failed, accountKey
	}
	committed, err := replaceSteamOptionsFile(ctx, config, info, before, next, func() error {
		current, err := steamSetupAccount(ctx, steam)
		if err != nil || current != account || verifySessionFolders(steam, directory) != nil {
			return errors.New("the active Steam account changed")
		}
		dirEntry, dirErr := steam.Lstat(directory)
		opened, openErr := config.Stat(".")
		if dirErr != nil || openErr != nil || !os.SameFile(dirEntry, opened) {
			return errors.New("the Steam configuration folder changed")
		}
		return d.stopped(ctx)
	})
	if err != nil {
		if !committed {
			if err := persistSteamOptionsReceipt(context.WithoutCancel(ctx), app, receiptName, old, prior); err != nil {
				return failed, accountKey
			}
		}
		if errors.Is(err, errSteamOptionsBusy) {
			return waiting, accountKey
		}
		return failed, accountKey
	}
	if err := save(finished); err != nil {
		return failed, accountKey
	}
	if restore {
		out := view("disabled", "Restored Planet Crafter’s original Steam launch options.")
		out.CanEnable = true
		return out, accountKey
	}
	out := view("ready", "Steam invitations will use Player Sync.")
	out.CanRestore = true
	return out, accountKey
}

func steamSetupAccount(ctx context.Context, steam *os.Root) (string, error) {
	if err := verifySessionFolders(steam, "config"); err != nil {
		return "", errors.New("could not read the active Steam account")
	}
	data, info, err := readSteamOptionsFile(ctx, steam, "config/loginusers.vdf", steamVDFLimit)
	if err != nil || info == nil {
		return "", errors.New("could not read the active Steam account")
	}
	account, err := mostRecentSteamAccount(data)
	if err != nil || account == "" || len(account) > 10 || strings.Trim(account, "0123456789") != "" {
		return "", errors.New("could not identify one active Steam account")
	}
	return account, nil
}

func readSteamOptionsFile(ctx context.Context, root *os.Root, name string, limit int64) ([]byte, os.FileInfo, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > limit {
		return nil, nil, errors.New("invalid Steam configuration file")
	}
	raw, present, err := readProvisionFile(ctx, root, name)
	if err != nil || !present || int64(len(raw)) != info.Size() {
		return nil, nil, errors.New("Steam configuration changed during inspection")
	}
	current, err := root.Lstat(name)
	if err != nil || !sameVortexFile(info, current) {
		return nil, nil, errors.New("Steam configuration changed during inspection")
	}
	return raw, info, nil
}

func readSteamOptionsReceipt(ctx context.Context, app *os.Root, name string) (steamOptionsReceipt, []byte, error) {
	var receipt steamOptionsReceipt
	raw, info, err := readSteamOptionsFile(ctx, app, name, 4096)
	if err != nil || info == nil {
		return receipt, nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&receipt) != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
		return receipt, nil, errors.New("invalid Steam setup receipt")
	}
	switch receipt.State {
	case "owned", "installing", "restoring", "disabled":
	default:
		return receipt, nil, errors.New("invalid Steam setup receipt")
	}
	executable, prefix := strings.CutPrefix(receipt.Value, "\"")
	executable, suffix := strings.CutSuffix(executable, "\" %command%")
	base := filepath.Base(executable)
	if !prefix || !suffix || !filepath.IsAbs(executable) || !safeSteamLaunchArgument(executable) ||
		strings.ContainsAny(executable, "$%") || base != "player-sync-steam" && base != "player-sync-steam.exe" {
		return receipt, nil, errors.New("invalid Steam setup receipt")
	}
	return receipt, raw, nil
}

func persistSteamOptionsReceipt(ctx context.Context, app *os.Root, name string, before, after []byte) error {
	if err := replaceProvisionFile(ctx, app, name, before, after); err != nil {
		return err
	}
	raw, present, err := readProvisionFile(context.WithoutCancel(ctx), app, name)
	if err != nil || present != (after != nil) || !bytes.Equal(raw, after) {
		return errors.New("could not read back Steam setup ownership")
	}
	return syncSteamOptionsDir(app)
}

func replaceSteamOptionsFile(ctx context.Context, dir *os.Root, info os.FileInfo, before, after []byte, confirm func() error) (bool, error) {
	const target = "localconfig.vdf"
	f, err := createUnique(dir, ".playersync-steam-", ".part")
	if err != nil {
		return false, err
	}
	tmp := filepath.Base(f.Name())
	defer dir.Remove(tmp)
	if err = f.Chmod(info.Mode().Perm()); err == nil {
		if _, err = f.Write(after); err == nil {
			err = f.Sync()
		}
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return false, err
	}
	if err := confirm(); err != nil {
		return false, err
	}
	current, actual, err := readSteamOptionsFile(ctx, dir, target, steamOptionsLimit)
	if err != nil || actual == nil || !sameVortexFile(info, actual) || !bytes.Equal(current, before) {
		return false, errors.New("Steam settings changed before the update")
	}
	if err := dir.Rename(tmp, target); err != nil {
		return false, err
	}
	current, _, err = readSteamOptionsFile(context.WithoutCancel(ctx), dir, target, steamOptionsLimit)
	if err != nil || !bytes.Equal(current, after) {
		return true, errors.New("could not read back the updated Steam launch options")
	}
	return true, syncSteamOptionsDir(dir)
}

func syncSteamOptionsDir(root *os.Root) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
