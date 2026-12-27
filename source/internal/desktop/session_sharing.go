package desktop

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

const guestPolicyName = "config/local.planetcrafter.playersync.multiplayer.cfg"

type sessionSharingPolicy struct {
	enforce       bool
	share         bool
	shareExplicit bool
}

func defaultSessionSharingPolicy() sessionSharingPolicy {
	return sessionSharingPolicy{enforce: true, share: true}
}

// Read the existing profile without writing or following redirected settings.
// An absent key, file or configuration directory uses the game bridge default.
func readSessionSharingPolicy(ctx context.Context, directory string) (sessionSharingPolicy, error) {
	if err := ctx.Err(); err != nil {
		return sessionSharingPolicy{}, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return sessionSharingPolicy{}, err
	}
	defer root.Close()
	parent, err := root.Lstat("config")
	if errors.Is(err, fs.ErrNotExist) {
		return defaultSessionSharingPolicy(), ctx.Err()
	}
	if err != nil {
		return sessionSharingPolicy{}, err
	}
	invalid := errors.New("the multiplayer policy is not a stable, ordinary file")
	if !parent.IsDir() || bridgeReparse(parent) {
		return sessionSharingPolicy{}, invalid
	}
	folder, err := root.OpenRoot("config")
	if err != nil {
		return sessionSharingPolicy{}, err
	}
	defer folder.Close()
	current, err := folder.Stat(".")
	if err != nil || !os.SameFile(parent, current) {
		return sessionSharingPolicy{}, invalid
	}
	name := path.Base(guestPolicyName)
	original, err := folder.Lstat(name)
	var data []byte
	if !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return sessionSharingPolicy{}, err
		}
		if !original.Mode().IsRegular() || bridgeReparse(original) || original.Size() > sessionConfigLimit {
			return sessionSharingPolicy{}, invalid
		}
		file, err := setupOpenDLL(folder, name, original)
		if err != nil {
			return sessionSharingPolicy{}, err
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, original.Size()+1))
		if err != nil || int64(len(data)) != original.Size() {
			return sessionSharingPolicy{}, invalid
		}
		after, err := folder.Lstat(name)
		if err != nil || bridgeReparse(after) || !sameVortexFile(original, after) {
			return sessionSharingPolicy{}, invalid
		}
	}
	after, err := root.Lstat("config")
	if err != nil || bridgeReparse(after) || !os.SameFile(parent, after) {
		return sessionSharingPolicy{}, invalid
	}
	if err := ctx.Err(); err != nil {
		return sessionSharingPolicy{}, err
	}
	return parseSessionSharingPolicy(data)
}

// Keep policy syntax in step with the bridge. Gameplay schemas still require
// every reviewed field, while missing local policy keys have defaults.
func parseSessionSharingPolicy(data []byte) (sessionSharingPolicy, error) {
	invalid := errors.New("the multiplayer policy contains duplicate or invalid settings")
	if len(data) > sessionConfigLimit || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return sessionSharingPolicy{}, invalid
	}
	result := defaultSessionSharingPolicy()
	seen := make(map[string]bool, 4)
	section := ""
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			name, ok := strings.CutSuffix(line[1:], "]")
			section = strings.ToLower(strings.TrimSpace(name))
			if !ok || section == "" || strings.ContainsAny(section, "[]\r") {
				return sessionSharingPolicy{}, invalid
			}
			continue
		}
		key, value, assigned := strings.Cut(line, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		if !assigned || key == "" || strings.ContainsRune(line, '\r') {
			return sessionSharingPolicy{}, invalid
		}
		value = strings.TrimSpace(value)
		switch {
		case section == "multiplayer" && (key == "enforcemodcompatibility" || key == "sharemanifestwithhost" || key == "strictmodparity"):
			value = strings.ToLower(value)
			if seen[key] || (value != "true" && value != "false") {
				return sessionSharingPolicy{}, invalid
			}
			seen[key] = true
			if key == "enforcemodcompatibility" {
				result.enforce = value == "true"
			}
			if key == "sharemanifestwithhost" {
				result.share = value == "true"
				result.shareExplicit = true
			}
		case section == "multiplayer mod rules" && key == "rules":
			if seen[key] || !validLocalSessionRules(value) {
				return sessionSharingPolicy{}, invalid
			}
			seen[key] = true
		}
	}
	return result, nil
}

func validLocalSessionRules(value string) bool {
	ids := make(map[string]bool)
	for _, rule := range strings.Split(value, ";") {
		if rule == "" {
			continue
		}
		parts := strings.Split(rule, ":")
		if len(parts) < 2 || len(parts) > 3 || len(parts[0]) == 0 || len(parts[0]) > 128 {
			return false
		}
		for _, c := range parts[0] {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
				return false
			}
		}
		id := strings.ToLower(parts[0])
		if ids[id] || len(ids) == 128 {
			return false
		}
		ids[id] = true
		switch parts[1] {
		case "Optional", "Required", "Exact", "HostOnly", "Prohibited":
		default:
			return false
		}
		if len(parts) != 3 {
			continue
		}
		version := strings.Split(parts[2], ".")
		if parts[1] != "Required" || len(parts[2]) > 43 || len(version) < 2 || len(version) > 4 {
			return false
		}
		for _, field := range version {
			number, err := strconv.ParseUint(field, 10, 31)
			if err != nil || strconv.FormatUint(number, 10) != field {
				return false
			}
		}
	}
	return true
}

func (a *App) guestSharingDefault(ctx context.Context, directory string) bool {
	policy, err := readSessionSharingPolicy(ctx, directory)
	if err != nil {
		a.sessionAudit("sharing default unavailable", "warn", "Could not read this profile’s multiplayer policy. Review and choose inventory sharing for this session.")
		return false
	}
	return policy.share
}

// Record the selected value even when disabled, because a missing key would
// take the bridge's enabled default. Write only inside this new private run.
func (a *App) applyGuestSharing(stage sessionStage, share bool) error {
	if err := a.writeGuestPolicy(stage, share); err != nil {
		a.sessionAudit("sharing setup failed", "warn", "Could not apply the approved sharing setting in the private session.")
		return errors.New("Could not prepare private session sharing. Review the invitation and try again")
	}
	if share {
		a.sessionAudit("sharing approved", "info", "Inventory sharing enabled for the approved temporary session.")
	} else {
		a.sessionAudit("sharing disabled", "info", "Inventory sharing disabled for the approved temporary session.")
	}
	return nil
}

func (a *App) writeGuestPolicy(stage sessionStage, share bool) error {
	run, err := a.sessionRunBasename(stage)
	if err != nil {
		return err
	}
	runs, err := a.privateSessionDir(sessionRunsDir, false)
	if err != nil {
		return err
	}
	defer runs.Close()
	target := path.Join(run, "BepInEx")
	if err := verifySessionFolders(runs, target); err != nil {
		return err
	}
	root, err := runs.OpenRoot(target)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := verifyDirectory(root, "config", true); err != nil {
		return err
	}
	if err := verifySessionFolders(root, "config"); err != nil {
		return err
	}
	return syncWrite(root, guestPolicyName, []byte("[Multiplayer]\nShareManifestWithHost = "+strconv.FormatBool(share)+"\n"))
}
