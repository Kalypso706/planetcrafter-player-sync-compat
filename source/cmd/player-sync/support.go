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
	"strconv"
	"time"

	"planetcrafter-player-sync/internal/desktopupdate"
)

const defaultMonitorAddress = "127.0.0.1:48120"
const supportUsage = "player-sync support [-listen 127.0.0.1:PORT] status|suggest STEP|end"
const supportSteps = "Steps: manager, profiles, activate, import, guest, host, compare, bridge, updates"
const supportJSONLimit = 8192

type supportCommand struct {
	Action string `json:"action"`
	Step   string `json:"step,omitempty"`
}

// This view intentionally omits pairing fields, local context, and unknown fields.
type cliSupportView struct {
	Role     string              `json:"role,omitempty"`
	Phase    string              `json:"phase"`
	Expires  int64               `json:"expires,omitempty"`
	Reason   string              `json:"reason,omitempty"`
	Peer     *cliSupportPeer     `json:"peer,omitempty"`
	Proposal *cliSupportProposal `json:"proposal,omitempty"`
	Result   *cliSupportResult   `json:"result,omitempty"`
}

type cliSupportPeer struct {
	Version             string  `json:"version"`
	Updates             bool    `json:"updates"`
	Manager             string  `json:"manager"`
	ProfileCount        uint64  `json:"profileCount"`
	ActiveProfile       bool    `json:"activeProfile"`
	BridgeReady         bool    `json:"bridgeReady"`
	GameRunning         bool    `json:"gameRunning"`
	PlayRole            string  `json:"playRole,omitempty"`
	CompatibilityIssues *uint64 `json:"compatibilityIssues,omitempty"`
}

type cliSupportProposal struct {
	ID   uint64 `json:"id"`
	Step string `json:"step"`
}

type cliSupportResult struct {
	ID      uint64 `json:"id"`
	Outcome string `json:"outcome"`
}

func runSupport(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("support", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", defaultMonitorAddress, "local monitor address")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := fmt.Fprintln(out, supportUsage+"\n"+supportSteps)
			return err
		}
		return errors.New(supportUsage)
	}
	command, err := parseSupportCommand(flags.Args())
	if err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(*listen)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host != "127.0.0.1" || portErr != nil || n == 0 {
		return errors.New("the support monitor address must use 127.0.0.1 and a valid port")
	}
	origin := "http://127.0.0.1:" + strconv.FormatUint(n, 10)
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	var monitor struct {
		Product  string `json:"product"`
		Protocol int    `json:"protocol"`
		CSRF     string `json:"csrf"`
	}
	if err := requestSupportJSON(ctx, client, origin, "/api/desktop-info", "", nil, &monitor); err != nil {
		return err
	}
	token, err := hex.DecodeString(monitor.CSRF)
	if monitor.Product != "planetcrafter-player-sync" || monitor.Protocol != 1 || err != nil || len(token) != 32 {
		return errors.New("the local service is not a compatible Player Sync monitor")
	}
	var body []byte
	if command.Action != "status" {
		body, err = json.Marshal(command)
		if err != nil {
			return err
		}
	}
	var view cliSupportView
	if err := requestSupportJSON(ctx, client, origin, "/api/support", monitor.CSRF, body, &view); err != nil {
		return err
	}
	if !view.valid() {
		return errors.New("the local monitor returned invalid support status")
	}
	return json.NewEncoder(out).Encode(view)
}

func parseSupportCommand(args []string) (supportCommand, error) {
	switch {
	case len(args) == 1 && supportValueIs(args[0], "status", "end"):
		return supportCommand{Action: args[0]}, nil
	case len(args) == 2 && args[0] == "suggest" && validSupportStep(args[1]):
		return supportCommand{Action: args[0], Step: args[1]}, nil
	default:
		return supportCommand{}, errors.New(supportUsage + "\n" + supportSteps)
	}
}

func requestSupportJSON(ctx context.Context, client *http.Client, origin, path, csrf string, body []byte, into any) error {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, origin+path, bytes.NewReader(body))
	if err != nil {
		return errors.New("could not prepare a local support request")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.Header.Set("X-CSRF-Token", csrf)
	}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("could not reach the local Player Sync monitor. Open Player Sync and try again")
	}
	defer res.Body.Close()
	if path == "/api/support" && res.StatusCode == http.StatusNotFound {
		return errors.New("this Player Sync monitor does not support AI Support. Update Player Sync and reopen it")
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the local monitor rejected the support request (HTTP %d)", res.StatusCode)
	}
	mediaType, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return errors.New("the local monitor returned an invalid support response")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, supportJSONLimit+1))
	if err != nil || len(raw) > supportJSONLimit || json.Unmarshal(raw, into) != nil {
		return errors.New("the local monitor returned an invalid support response")
	}
	return nil
}

func validSupportStep(step string) bool {
	return supportValueIs(step, "manager", "profiles", "activate", "import", "guest", "host", "compare", "bridge", "updates")
}

func supportValueIs(s string, candidates ...string) bool {
	for _, candidate := range candidates {
		if s == candidate {
			return true
		}
	}
	return false
}

func (v cliSupportView) valid() bool {
	if !supportValueIs(v.Role, "", "player", "helper") ||
		!supportValueIs(v.Phase, "idle", "starting", "waiting", "confirm", "active", "ended") ||
		!supportValueIs(v.Reason, "", "closed", "expired", "unavailable", "invite-unavailable", "invalid-data", "disconnected") ||
		v.Expires < 0 {
		return false
	}
	if v.Peer != nil && (!desktopupdate.IsVersion(v.Peer.Version) ||
		!supportValueIs(v.Peer.Manager, "", "unknown", "manual", "vortex", "r2modman", "thunderstore", "modconfmenu") ||
		!supportValueIs(v.Peer.PlayRole, "", "host", "guest")) {
		return false
	}
	if v.Proposal != nil && (v.Proposal.ID == 0 || !validSupportStep(v.Proposal.Step)) {
		return false
	}
	return v.Result == nil || (v.Result.ID != 0 && supportValueIs(v.Result.Outcome, "reviewed", "declined", "expired"))
}
