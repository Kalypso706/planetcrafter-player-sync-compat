package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"planetcrafter-player-sync/internal/desktop"
	"planetcrafter-player-sync/internal/desktopupdate"
)

const operatorUsage = `Usage: player-sync operator [-listen 127.0.0.1:PORT] COMMAND
  status
  setup status
  session status
  profiles list
  profiles backup ID
  profiles remove ID --confirm
  profiles restore BACKUP_ID [--name NAME]
  profiles discard-backup BACKUP_ID --confirm
  profiles activate ID`

const operatorJSONLimit = 16 << 20

var operatorID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type operatorAction struct {
	Action  string `json:"action,omitempty"`
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	Confirm bool   `json:"confirm,omitempty"`
}

type operatorScope struct {
	Root    string `json:"root"`
	Manager string `json:"manager"`
}

type operatorState struct {
	operatorScope
	Connected bool   `json:"connected"`
	GameOpen  bool   `json:"game_open"`
	GameState string `json:"game_state"`
	Guest     struct {
		Phase        string `json:"phase"`
		RetryPending bool   `json:"retryPending"`
	} `json:"guest_session"`
	Host struct {
		Phase string `json:"phase"`
	} `json:"host_launch"`
	SteamLaunch struct {
		Pending bool `json:"pending_launch"`
	} `json:"steam_launch_hint"`
}

type operatorSetup struct {
	Manager          string `json:"manager"`
	BepInEx          bool   `json:"bepinex"`
	ModConfMenu      bool   `json:"modconfmenu"`
	InstalledMatches bool   `json:"installed_matches"`
}

type operatorSession struct {
	Role      string `json:"role"`
	Phase     string `json:"phase"`
	Admission string `json:"admission,omitempty"`
	Steam     bool   `json:"steamInvite"`
}

type operatorProfile struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Items []struct{} `json:"items"`
}

type operatorBackup struct {
	ID        string    `json:"id"`
	ProfileID string    `json:"profile_id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	ItemCount int       `json:"item_count"`
}

type operatorLibrary struct {
	OK                bool              `json:"ok"`
	Revision          string            `json:"revision"`
	Profiles          []operatorProfile `json:"profiles"`
	Active            *operatorProfile  `json:"active"`
	ActiveIDs         []string          `json:"active_ids"`
	Backups           []operatorBackup  `json:"backups"`
	BackupID          string            `json:"backup_id"`
	RestoredProfileID string            `json:"restored_profile_id"`
	Plan              *struct {
		Ready    bool              `json:"ready"`
		Warnings []json.RawMessage `json:"warnings"`
	} `json:"plan"`
}

type operatorMonitor struct {
	Product  string `json:"product"`
	Protocol int    `json:"protocol"`
	Version  string `json:"version"`
	CSRF     string `json:"csrf"`
}

type operatorClient struct {
	origin string
	info   operatorMonitor
	http   *http.Client
}

func runOperator(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("operator", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", defaultMonitorAddress, "local monitor address")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := fmt.Fprintln(out, operatorUsage)
			return err
		}
		return errors.New(operatorUsage)
	}
	command, action, err := parseOperatorCommand(flags.Args())
	if err != nil {
		return err
	}
	host, port, addressErr := net.SplitHostPort(*listen)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if addressErr != nil || host != "127.0.0.1" || portErr != nil || n == 0 {
		return errors.New("the operator address must use 127.0.0.1 and a valid port")
	}
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := operatorClient{
		origin: "http://127.0.0.1:" + strconv.FormatUint(n, 10),
		http: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := client.request(ctx, "/api/desktop-info", nil, &client.info); err != nil {
		return err
	}
	token, err := hex.DecodeString(client.info.CSRF)
	validToken := err == nil && len(token) == 32
	clear(token)
	if client.info.Product != "planetcrafter-player-sync" || client.info.Protocol != desktop.DesktopProtocol ||
		!desktopupdate.IsVersion(client.info.Version) || !validToken {
		return errors.New("the local service is not a compatible Player Sync monitor")
	}
	value, err := client.execute(ctx, command, action)
	if err != nil {
		return err
	}
	// Projected responses never include the installation path, CSRF token,
	// inventory contents, Steam details, or the server's free-text reasons.
	return json.NewEncoder(out).Encode(value)
}

func parseOperatorCommand(args []string) (string, operatorAction, error) {
	usage := errors.New(operatorUsage)
	switch {
	case len(args) == 1 && args[0] == "status":
		return "status", operatorAction{}, nil
	case len(args) == 2 && args[1] == "status" && supportValueIs(args[0], "setup", "session"):
		return args[0], operatorAction{}, nil
	case len(args) == 2 && args[0] == "profiles" && args[1] == "list":
		return "profiles", operatorAction{}, nil
	case len(args) >= 3 && args[0] == "profiles" && operatorID.MatchString(args[2]):
		action := operatorAction{Action: args[1], ID: args[2]}
		switch action.Action {
		case "backup", "activate":
			if len(args) == 3 {
				return "profiles", action, nil
			}
		case "remove", "discard-backup":
			if len(args) != 4 || args[3] != "--confirm" {
				return "", operatorAction{}, errors.New("repeat the selected action with --confirm after reviewing its target ID")
			}
			action.Action = strings.ReplaceAll(action.Action, "-", "_")
			action.Confirm = true
			return "profiles", action, nil
		case "restore":
			action.Action = "restore_backup"
			if len(args) == 3 {
				return "profiles", action, nil
			}
			if len(args) == 5 && args[3] == "--name" {
				action.Name = strings.TrimSpace(args[4])
				if validOperatorLabel(action.Name) {
					return "profiles", action, nil
				}
			}
		}
	}
	return "", operatorAction{}, usage
}

func validOperatorLabel(label string) bool {
	return label != "" && len([]rune(label)) <= 80 && strings.IndexFunc(label, unicode.IsControl) < 0
}

func (c operatorClient) request(ctx context.Context, path string, payload any, out any) error {
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return errors.New("could not prepare the operator request")
		}
		method, body = http.MethodPost, bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, body)
	if err != nil {
		return errors.New("could not prepare the local operator request")
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", c.origin)
		req.Header.Set("X-CSRF-Token", c.info.CSRF)
	}
	req.Header.Set("User-Agent", "PlayerSync-Operator/"+desktop.DesktopVersion)
	res, err := c.http.Do(req)
	if err != nil {
		if payload != nil {
			return errors.New("the monitor did not confirm the operator action. List profiles to check the result before retrying")
		}
		return errors.New("could not reach the Player Sync monitor. Open Player Sync and try again")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		switch res.StatusCode {
		case http.StatusConflict:
			return errors.New("the monitor rejected the action because the profile or installation changed. List profiles and review the target again")
		case http.StatusUnprocessableEntity:
			return errors.New("the monitor declined the profile action. Check the selected target, active profiles, and backup list")
		default:
			return fmt.Errorf("the monitor rejected the operator request (HTTP %d)", res.StatusCode)
		}
	}
	mediaType, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return errors.New("the monitor returned an invalid operator response")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, operatorJSONLimit+1))
	if err != nil || len(raw) > operatorJSONLimit || json.Unmarshal(raw, out) != nil {
		return errors.New("the monitor returned an invalid operator response")
	}
	return nil
}

func (c operatorClient) state(ctx context.Context) (operatorState, error) {
	var state operatorState
	err := c.request(ctx, "/api/state", nil, &state)
	return state, err
}

func operatorManager(value string) string {
	if supportValueIs(value, "manual", "vortex", "r2modman", "thunderstore", "modconfmenu") {
		return value
	}
	return "unknown"
}

func (c operatorClient) execute(ctx context.Context, command string, action operatorAction) (any, error) {
	switch command {
	case "status":
		state, err := c.state(ctx)
		if err != nil {
			return nil, err
		}
		return struct {
			Version              string `json:"version"`
			Manager              string `json:"manager"`
			InstallationSelected bool   `json:"installation_selected"`
			GameOpen             bool   `json:"game_open"`
			ServiceConnected     bool   `json:"service_connected"`
		}{c.info.Version, operatorManager(state.Manager), state.Root != "", state.GameOpen, state.Connected}, nil
	case "setup":
		var view operatorSetup
		if err := c.request(ctx, "/api/setup", nil, &view); err != nil {
			return nil, err
		}
		view.Manager = operatorManager(view.Manager)
		return view, nil
	case "session":
		var view operatorSession
		if err := c.request(ctx, "/api/guest-session", nil, &view); err != nil {
			return nil, err
		}
		if !supportValueIs(view.Role, "", "host", "guest") {
			view.Role = ""
		}
		if !supportValueIs(view.Phase, "idle", "preparing", "waiting", "reviewing", "syncing", "ready",
			"launching", "joining", "hosting", "running", "ended", "failed", "steamWaiting", "steamConfirm", "awaitingExit") {
			view.Phase = "unknown"
		}
		if !supportValueIs(view.Admission, "", "connected", "unverified") {
			view.Admission = ""
		}
		return view, nil
	case "profiles":
		return c.profiles(ctx, action)
	default:
		return nil, errors.New(operatorUsage)
	}
}

type operatorProfileSummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ItemCount int    `json:"item_count"`
	Protected bool   `json:"active_in_any_installation"`
}

func (c operatorClient) profiles(ctx context.Context, action operatorAction) (any, error) {
	const path = "/api/modpack-profiles"
	var library operatorLibrary
	if action.Action == "" {
		if err := c.request(ctx, path, nil, &library); err != nil {
			return nil, err
		}
		return library.summary()
	}
	scope, err := c.state(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.request(ctx, path, nil, &library); err != nil {
		return nil, err
	}
	revision, err := hex.DecodeString(library.Revision)
	if !library.OK || !((err == nil && len(revision) == 32) || library.Revision == "missing") {
		return nil, errors.New("the monitor did not return a valid profile library revision")
	}
	current, err := c.state(ctx)
	if err != nil {
		return nil, err
	}
	if current.operatorScope != scope.operatorScope {
		return nil, errors.New("the selected installation changed. List profiles and review the target again")
	}
	if action.Action == "activate" {
		if current.GameOpen || !supportValueIs(current.GameState, "", "closed") {
			return nil, errors.New("close Planet Crafter before activating a different profile")
		}
		if !supportValueIs(current.Guest.Phase, "", "idle", "ended", "failed") || current.Guest.RetryPending ||
			supportValueIs(current.Host.Phase, "checking", "starting", "verifying") || current.SteamLaunch.Pending {
			return nil, errors.New("finish or cancel the pending multiplayer session before activating a different profile")
		}
	}
	body := struct {
		operatorAction
		Root     string `json:"root"`
		Revision string `json:"revision"`
	}{action, scope.Root, library.Revision}
	var result operatorLibrary
	if err := c.request(ctx, path, body, &result); err != nil {
		return nil, err
	}
	if !result.OK {
		return nil, errors.New("the monitor did not confirm the profile action")
	}
	output := struct {
		Action            string `json:"action"`
		ID                string `json:"id"`
		BackupID          string `json:"backup_id,omitempty"`
		RestoredProfileID string `json:"restored_profile_id,omitempty"`
		Ready             *bool  `json:"ready,omitempty"`
		WarningCount      int    `json:"warning_count,omitempty"`
	}{Action: action.Action, ID: action.ID}
	switch action.Action {
	case "backup", "remove":
		if !operatorID.MatchString(result.BackupID) {
			return nil, errors.New("the monitor did not return a backup receipt. List profiles to check the result")
		}
		output.BackupID = result.BackupID
	case "restore_backup":
		if !operatorID.MatchString(result.RestoredProfileID) {
			return nil, errors.New("the monitor did not return a restored profile receipt. List profiles to check the result")
		}
		output.RestoredProfileID = result.RestoredProfileID
	case "activate":
		if result.Active == nil || result.Active.ID != action.ID || result.Plan == nil {
			return nil, errors.New("the monitor did not confirm activation. List profiles to check the result")
		}
		output.Ready = &result.Plan.Ready
		output.WarningCount = len(result.Plan.Warnings)
	}
	return output, nil
}

func (library operatorLibrary) summary() (any, error) {
	if !library.OK {
		return nil, errors.New("the monitor did not confirm the profile library")
	}
	active := make(map[string]bool, len(library.ActiveIDs)+1)
	for _, id := range library.ActiveIDs {
		active[id] = true
	}
	var selected string
	if library.Active != nil {
		selected = library.Active.ID
		if !operatorID.MatchString(selected) {
			return nil, errors.New("the monitor returned an invalid active profile")
		}
		active[selected] = true
	}
	profiles := make([]operatorProfileSummary, 0, len(library.Profiles))
	for _, profile := range library.Profiles {
		if !operatorID.MatchString(profile.ID) || !validOperatorLabel(profile.Name) {
			return nil, errors.New("the monitor returned an invalid profile")
		}
		profiles = append(profiles, operatorProfileSummary{profile.ID, profile.Name, len(profile.Items), active[profile.ID]})
	}
	backups := append([]operatorBackup{}, library.Backups...)
	for _, backup := range backups {
		if !operatorID.MatchString(backup.ID) || !operatorID.MatchString(backup.ProfileID) ||
			!validOperatorLabel(backup.Name) || backup.CreatedAt.IsZero() || backup.ItemCount < 0 {
			return nil, errors.New("the monitor returned an invalid profile backup")
		}
	}
	return struct {
		ActiveID string                   `json:"active_id"`
		Profiles []operatorProfileSummary `json:"profiles"`
		Backups  []operatorBackup         `json:"backups"`
	}{selected, profiles, backups}, nil
}
