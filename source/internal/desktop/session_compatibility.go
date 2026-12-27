package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	sessionCheckFile     = "session-check.json"
	sessionCheckLimit    = 8 << 10
	sessionIssueLimit    = 16
	sessionResultMaxAge  = 30 * time.Minute
	sessionSettingsLimit = 120
)

var (
	sessionPluginID        = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	sessionVersion         = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})(\.(0|[1-9][0-9]{0,9})){1,3}$`)
	sessionDigest          = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sessionSettingsDecimal = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]{0,8}[1-9])?$`)
	sessionSettingsSchemas = map[string]struct{ tag, path string }{
		"local.planetcrafter.rovergears":                {"R1", "config/local.planetcrafter.rovergears.cfg"},
		"com.frozenshtoldts.inventorystacking":          {"I1", inventoryStackingConfig},
		"deadinternet.planetcrafter.equipmentextend":    {"E1", "config/deadinternet.planetcrafter.equipmentextend.cfg"},
		"rodikh.planetcrafter.autocrafterlimits":        {"A1", "config/rodikh.planetcrafter.autocrafterlimits.cfg"},
		"aedenthorn.StorageCustomization":               {"S1", "config/aedenthorn.StorageCustomization.cfg"},
		"Tjatja.theplanetcraftermods.CorridorsExtended": {"C1", "config/Tjatja.theplanetcraftermods.CorridorsExtended.cfg"},
		"aedenthorn.AutoMine":                           {"M1", "config/aedenthorn.AutoMine.cfg"},
		"aedenthorn.CraftFromContainers":                {"F1", craftFromContainersConfig},
	}
)

type sessionIssue struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

type sessionCheckDocument struct {
	Version   int            `json:"version"`
	Session   string         `json:"session"`
	Updated   int64          `json:"updated"`
	Issues    []sessionIssue `json:"issues"`
	Truncated bool           `json:"truncated"`
	Live      bool           `json:"live"`
}

type sessionCompatibilityView struct {
	Status    string         `json:"status"`
	Updated   int64          `json:"updated,omitempty"`
	Issues    []sessionIssue `json:"issues,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
	Live      bool           `json:"live,omitempty"`
}

func readSessionCheck(root *os.Root, now time.Time) (sessionCheckDocument, error) {
	raw, err := readProfileDocument(root, sessionCheckFile, sessionCheckLimit)
	if err != nil {
		return sessionCheckDocument{}, err
	}
	return parseSessionCheck(raw, now)
}

func parseSessionCheck(raw []byte, now time.Time) (sessionCheckDocument, error) {
	var doc sessionCheckDocument
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&doc); err != nil {
		return doc, errors.New("session check has malformed JSON or unknown fields")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return doc, errors.New("session check contains trailing data")
	}
	if doc.Version != 1 || doc.Updated <= 0 || doc.Updated > now.Add(5*time.Second).Unix() ||
		!bindingSessionID.MatchString(doc.Session) || doc.Issues == nil || len(doc.Issues) > sessionIssueLimit ||
		((doc.Truncated || doc.Live) && len(doc.Issues) == 0) {
		return doc, errors.New("session check has an unsupported schema, timestamp, session or issue count")
	}
	seen := make(map[[2]string]bool, len(doc.Issues))
	for _, issue := range doc.Issues {
		key := [2]string{issue.ID, issue.Kind}
		if !validSessionIssue(issue) || seen[key] {
			return doc, errors.New("session check contains a duplicate or unsupported issue")
		}
		seen[key] = true
	}
	return doc, nil
}

func validSessionIssue(issue sessionIssue) bool {
	if issue.ID != "" && !sessionPluginID.MatchString(issue.ID) {
		return false
	}
	switch issue.Kind {
	case "missing":
		return issue.ID != "" && sessionVersion.MatchString(issue.Expected) && issue.Actual == ""
	case "version":
		return issue.ID != "" && sessionVersion.MatchString(issue.Expected) && sessionVersion.MatchString(issue.Actual)
	case "host-only", "prohibited", "extra":
		return issue.ID != "" && issue.Expected == "" && sessionVersion.MatchString(issue.Actual)
	case "hash":
		return issue.ID != "" && sessionDigest.MatchString(issue.Expected) &&
			(issue.Actual == "" || sessionDigest.MatchString(issue.Actual))
	case "settings":
		return issue.ID != "" && (issue.Expected == "" || sessionDigest.MatchString(issue.Expected) ||
			validSessionSettings(issue.ID, issue.Expected)) &&
			(issue.Actual == "" || sessionDigest.MatchString(issue.Actual))
	case "no-handshake", "inventory", "invalid":
		return issue.ID == "" && issue.Expected == "" && issue.Actual == ""
	default:
		return false
	}
}

// The bridge and staged config use the same reviewed field order. The
// bridge represents booleans as 0/1 and writes invariant single-precision
// decimals. Go and Mono may choose different round-trip decimal strings.
func validSessionSettings(id, vector string) bool {
	wire, ok := sessionSettingsSchemas[id]
	if !ok || len(vector) > sessionSettingsLimit {
		return false
	}
	tag, text, ok := strings.Cut(vector, ":")
	if !ok {
		return false
	}
	schema := sessionConfigForPath(wire.path)
	if id == "com.frozenshtoldts.inventorystacking" && tag == "I2" {
		schema = sessionConfigForBuild(wire.path, inventoryStacking208SHA)
	} else if tag != wire.tag {
		return false
	}
	if schema == nil {
		return false
	}
	values := strings.Split(text, ",")
	if len(values) != len(schema.fields) {
		return false
	}
	for i, field := range schema.fields {
		value := values[i]
		switch field.kind {
		case "bool":
			if value != "0" && value != "1" {
				return false
			}
		case "int":
			if value == "" || field.canonical(value) != value {
				return false
			}
		case "float":
			if !sessionSettingsDecimal.MatchString(value) || field.canonical(value) == "" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func nextSessionCompatibility(doc sessionCheckDocument, err error, bindings bindingView, now time.Time) sessionCompatibilityView {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return sessionCompatibilityView{Status: "missing"}
	case err != nil:
		return sessionCompatibilityView{Status: "invalid"}
	case !activeSessionCheck(doc, bindings, now):
		return sessionCompatibilityView{Status: "stale"}
	case len(doc.Issues) == 0:
		return sessionCompatibilityView{Status: "missing"}
	default:
		return sessionCompatibilityView{
			Status: "mismatch", Updated: doc.Updated, Issues: doc.Issues, Truncated: doc.Truncated, Live: doc.Live,
		}
	}
}

func activeSessionCheck(doc sessionCheckDocument, bindings bindingView, now time.Time) bool {
	bindings = bindingAge(bindings, now)
	return bindings.Status == "ready" && !bindings.Stale && doc.Session == bindings.Session &&
		now.Sub(time.Unix(doc.Updated, 0)) <= sessionResultMaxAge
}

// updateSessionCompatibility runs with a.mu held and no filesystem access.
func (a *App) updateSessionCompatibility(doc sessionCheckDocument, err error, now time.Time) {
	before := a.sessionCompatibility
	after := nextSessionCompatibility(doc, err, a.bindings, now)
	a.sessionCompatibility = after
	a.counters["Session compatibility receipt inspections"]++
	if after.Status == "invalid" {
		a.counters["Session compatibility receipts invalid"]++
	}
	if after.Status == "stale" {
		a.counters["Session compatibility receipts stale"]++
	}
	if after.Status == "mismatch" && (after.Updated != before.Updated || after.Status != before.Status || after.Live != before.Live) {
		a.counters["Session compatibility reports observed"]++
		a.record(event{now.UTC(), "info", "Player Sync", "Read a multiplayer compatibility report for this profile."})
	}
	if after.Status == "invalid" && after.Status != before.Status {
		a.record(event{now.UTC(), "warn", "Player Sync", "The multiplayer compatibility receipt could not be validated."})
	}
}
