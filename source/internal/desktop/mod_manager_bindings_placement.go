package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

const (
	managerArchitectGUID     = "davemuziek.planetcrafter.architect"
	managerFreehandGUID      = "davemuziek.theplanetcraftermods.freehandplacement"
	managerFreehandSHA       = "70abfefa9a9c7cd601a248262a3145719e52b13529f0e04e47a72807729bf845"
	managerArchitectKeybinds = "ARCHITECT_keybinds.json"
	managerArchitectRebind   = "Change the keyboard or controller binding under Pause → ARCHITECT Settings → Structured Deployment → Activate."
)

const managerPlacementCompatibilityWarning = "ARCHITECT flags Freehand Placement as incompatible. " +
	"Freehand can override grid snapping even on separate keys. To avoid this, disable Freehand Placement before launch."

type managerPlacementFiles struct {
	architect, freehand         string
	seenArchitect, seenFreehand bool
	ambiguous                   bool
}

// The package inventory has already inspected plugin metadata from verified
// receipt bytes. Match the supported identities and pass only staged paths.
func (files *managerPlacementFiles) collect(pkg nativePackage, stopped map[string]bool) {
	for _, plugin := range pkg.Plugins {
		guid := strings.ToLower(plugin.ID)
		if stopped[guid] {
			continue
		}
		var member *string
		var seen *bool
		var version, digest string
		switch guid {
		case managerArchitectGUID:
			member, seen, version, digest = &files.architect, &files.seenArchitect, "1.6.2", sessionArchitectSHA
		case managerFreehandGUID:
			member, seen, version, digest = &files.freehand, &files.seenFreehand, "1.0.1", managerFreehandSHA
		default:
			continue
		}
		if *seen {
			files.ambiguous = true
		}
		*seen = true
		if plugin.Version == version && pkg.Files[plugin.File] == digest &&
			validLocalArchivePath(plugin.File) && runtimePluginPath(plugin.File) {
			*member = plugin.File
		}
	}
}

type managerPlacementReview struct {
	warnings      []string
	revision      string
	overlaps      int
	checked       bool
	unresolved    bool
	confirmedPair bool
}

type managerPlacementInput struct {
	value, origin string
	chord         managerChord
}

func inspectManagerPlacementInput(value, origin string, controller bool) (managerPlacementInput, bool) {
	if len(value) > 80 || !safeManagerConfigValue(value) {
		return managerPlacementInput{}, false
	}
	row := managerSetting{Key: "HoldKey", Value: value, ValueType: "KeyCode"}
	if controller {
		row.Key, row.ValueType = "Gamepad", ""
	}
	result := managerPlacementInput{value: value, origin: origin, chord: parseManagerChord(row)}
	device := "Keyboard"
	if controller {
		device = "Gamepad"
	}
	return result, result.chord.unbound || result.chord.device == device && result.chord.key != ""
}

// Refuse duplicate properties since a parser can otherwise take a different
// activation entry from the mod. The caller bounds the document size.
func decodeManagerKeybindObject(raw []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("expected a keybind object")
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		var value json.RawMessage
		if err != nil || !ok || fields[name] != nil || len(fields) >= 512 || d.Decode(&value) != nil {
			return nil, errors.New("malformed or ambiguous keybind object")
		}
		fields[name] = value
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return nil, errors.New("malformed keybind object")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("trailing keybind data")
	}
	return fields, nil
}

func readManagerArchitectActivation(ctx context.Context, root *os.Root, dll string) (inputs [2]managerPlacementInput, revision string, complete bool) {
	file := path.Join(path.Dir(dll), managerArchitectKeybinds)
	raw, err := sessionSourceFile(ctx, root, nil, file, 64<<10)
	if errors.Is(err, os.ErrNotExist) {
		// The reviewed build uses these defaults. With no settings file we
		// can point out a possible overlap, without asserting a saved choice.
		inputs[0], _ = inspectManagerPlacementInput("LeftAlt", "Documented default", false)
		inputs[1], _ = inspectManagerPlacementInput("LeftShoulder", "Documented default", true)
		return inputs, "defaults", true
	}
	if err != nil {
		return inputs, "unreadable", false
	}
	fields, err := decodeManagerKeybindObject(raw)
	revision = syncDigest(raw)
	if err != nil {
		return inputs, revision, false
	}
	activation, err := decodeManagerKeybindObject(fields["SD_Activate"])
	if err != nil {
		return inputs, revision, false
	}
	complete = true
	for i, field := range []string{"kb", "controller"} {
		var value *string
		if json.Unmarshal(activation[field], &value) != nil || value == nil {
			complete = false
			continue
		}
		input, ok := inspectManagerPlacementInput(*value, "Saved binding", i == 1)
		if !ok {
			complete = false
			continue
		}
		inputs[i] = input
	}
	return inputs, revision, complete
}

func readManagerFreehandKeyboard(ctx context.Context, root *os.Root, settings []managerSetting) (managerPlacementInput, int, bool) {
	for i, row := range settings {
		if strings.EqualFold(row.GUID, managerFreehandGUID) && row.Section == "General" && row.Key == "HoldKey" {
			input, ok := inspectManagerPlacementInput(row.Value, "Saved binding", false)
			return input, i, ok
		}
	}
	if _, err := sessionSourceFile(ctx, root, nil, "config/"+managerFreehandGUID+".cfg", 256<<10); errors.Is(err, os.ErrNotExist) {
		input, ok := inspectManagerPlacementInput("LeftAlt", "Documented default", false)
		return input, -1, ok
	}
	return managerPlacementInput{}, -1, false
}

func reviewManagerPlacementBindings(ctx context.Context, rootPath string, settings []managerSetting, files managerPlacementFiles) ([]managerSetting, managerPlacementReview) {
	var review managerPlacementReview
	if !files.seenArchitect || !files.seenFreehand || files.architect == "" || files.freehand == "" {
		return settings, review
	}
	review.checked = true
	root, err := openLocalInstallRoot(rootPath)
	if err == nil {
		defer root.Close()
	}
	if err != nil || files.ambiguous || !verifiedManagerPlacementDLLs(ctx, root, files) {
		review.revision, review.unresolved = "unverified", true
		review.warnings = append(review.warnings, "The current ARCHITECT and Freehand Placement files could not be verified for the placement shortcut check.")
		return settings, review
	}
	return managerPlacementAdvisories(ctx, root, settings, files.architect)
}

func managerPlacementAdvisories(ctx context.Context, root *os.Root, settings []managerSetting, architectDLL string) ([]managerSetting, managerPlacementReview) {
	// Call only after both enabled staged DLLs have passed verification.
	review := managerPlacementReview{
		checked: true, confirmedPair: true,
		warnings: []string{managerPlacementCompatibilityWarning},
	}
	architect, revision, complete := readManagerArchitectActivation(ctx, root, architectDLL)
	review.revision = revision
	freehandKeyboard, freehandRow, keyboardOK := readManagerFreehandKeyboard(ctx, root, settings)
	review.unresolved = !complete || !keyboardOK
	if review.unresolved {
		review.warnings = append(review.warnings, "Some placement bindings could not be read. Check Freehand Placement in F7 and ARCHITECT’s Activate settings in-game.")
	}
	freehandController, _ := inspectManagerPlacementInput("<Gamepad>/leftShoulder", "Built into Freehand Placement", true)
	freehandController.value = "LeftShoulder"
	freehand := [2]managerPlacementInput{freehandKeyboard, freehandController}
	freehandAction := "disables grid snapping while held or toggles freehand mode"
	for _, row := range settings {
		if strings.EqualFold(row.GUID, managerFreehandGUID) && row.Section == "General" && row.Key == "ToggleMode" {
			switch strings.ToLower(row.Value) {
			case "true":
				freehandAction = "toggles freehand mode"
			case "false":
				freehandAction = "disables grid snapping while held"
			}
		}
	}
	for i, device := range []string{"keyboard", "controller"} {
		if architect[i].origin != "" {
			settings = append(settings, managerPlacementRow(managerArchitectGUID, "ARCHITECT", "Structured Deployment", "Activate ("+device+")",
				architect[i], "Toggles Structured Deployment. "+managerArchitectRebind))
		}
		architectRow := len(settings) - 1
		freehandRowForDevice := freehandRow
		if freehandRowForDevice < 0 || i == 1 {
			if freehand[i].origin != "" {
				freehandRowForDevice = len(settings)
				settings = append(settings, managerPlacementRow(managerFreehandGUID, "Freehand Placement", "General", "HoldKey ("+device+")",
					freehand[i], "Freehand Placement "+freehandAction+"."))
			}
		}
		if architect[i].origin == "" || !managerChordsOverlap(architect[i].chord, freehand[i].chord) {
			continue
		}
		review.overlaps++
		source := "Saved"
		if architect[i].origin == "Documented default" || freehand[i].origin == "Documented default" {
			source = "Possible default"
		}
		note := fmt.Sprintf("%s %s overlap on %s while placing a building. ARCHITECT toggles Structured Deployment and Freehand Placement %s. %s",
			source, device, architect[i].value, freehandAction, managerArchitectRebind)
		if i == 0 && freehandRow >= 0 && !settings[freehandRow].ReadOnly {
			note += " You can also change Freehand Placement’s HoldKey here."
		}
		review.warnings = append(review.warnings, note)
		addManagerPlacementAdvisory(&settings[architectRow], note)
		if freehandRowForDevice >= 0 {
			addManagerPlacementAdvisory(&settings[freehandRowForDevice], note)
		}
	}
	return settings, review
}

func verifiedManagerPlacementDLLs(ctx context.Context, root *os.Root, files managerPlacementFiles) bool {
	for _, build := range [2][2]string{{files.architect, sessionArchitectSHA}, {files.freehand, managerFreehandSHA}} {
		raw, err := sessionSourceFile(ctx, root, nil, build[0], addonDLLLimit)
		if err != nil || syncDigest(raw) != build[1] {
			return false
		}
	}
	return ctx.Err() == nil && files.architect != files.freehand
}

func managerPlacementRow(guid, mod, section, key string, input managerPlacementInput, description string) managerSetting {
	value := input.value
	if input.chord.unbound {
		value = "Unbound"
	}
	return managerSetting{
		ID: syncDigest([]byte("manager-placement/" + guid + "/" + key)), GUID: guid, Mod: mod, Section: section, Key: key,
		Value: value, Kind: "text", Category: "binding", ReadOnly: true, Description: input.origin + ". " + description,
	}
}

func addManagerPlacementAdvisory(row *managerSetting, note string) {
	// A targeted explanation must not replace a different, stronger conflict.
	if row.Status != "conflict" {
		row.Status = "review"
	}
	if row.Reason == "" {
		row.Reason = note
	} else {
		row.Reason += " " + note
	}
}
