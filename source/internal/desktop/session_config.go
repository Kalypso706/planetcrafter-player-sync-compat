package desktop

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	sessionConfigLimit        = 64 << 10
	inventoryStackingConfig   = "config/com.frozenshtoldts.inventorystacking.cfg"
	inventoryStacking208SHA   = "4bff561c858eb60719e103de3a5f1da32affcf713b8e228bb3d632e8c60b489f"
	craftFromContainersConfig = "config/aedenthorn.CraftFromContainers.cfg"
	craftFromContainers072SHA = "9ef8109f5f8062350e63b837c4fd7c410524ade9cd2428caa3613ea1f2cb8629"
)

type sessionConfigField struct {
	section, key, kind string
	minimum, maximum   float64
}

type sessionConfigSchema struct {
	path, pluginID, pluginSHA256 string
	fields                       []sessionConfigField
}

// Each schema is tied to a reviewed deployed DLL. Keep the order and
// bounds of fields shared with SessionSettingPolicy.cs in step.
var sessionConfigSchemas = []sessionConfigSchema{
	{
		inventoryStackingConfig, "planetcrafterinventorystacking",
		"72d47d883099f72d7c13a6b4359aa9305f4e546c81bd6b626353ba6e770de184",
		[]sessionConfigField{
			{"General", "MaxStackSize", "int", 1, 9999},
			{"Drones", "DroneItemsPerTrip", "int", 1, 100000},
			{"LaunchPlatform", "LaunchPlatformMultiRocket", "bool", 0, 0},
			{"RemoteCraft", "RemoteCraftEnabled", "bool", 0, 0},
			{"RemoteCraft", "RemoteCraftRadius", "float", 1, 500},
		},
	},
	{
		"config/local.planetcrafter.rovergears.cfg", "rovergears",
		"a145ed0673e60d2c190159d8e854ea7b70204a60e217f72169237c8eb9e87fa7",
		[]sessionConfigField{
			{"General", "Enabled", "bool", 0, 0},
			{"General", "RequireTransmissionChip", "bool", 0, 0},
			{"Speed", "LowPercent", "int", 1, 200},
			{"Speed", "TrailPercent", "int", 1, 200},
			{"Speed", "FullPercent", "int", 1, 200},
			{"Speed", "OverdrivePercent", "int", 1, 200},
		},
	},
	{
		"config/deadinternet.planetcrafter.equipmentextend.cfg", "equipmentextend",
		"3ca3587995b03e7c9b68e365241c24e3b891908102c818b96ec548662698b863",
		[]sessionConfigField{
			{"General", "Enabled", "bool", 0, 0},
			{"Slots", "ExtraEquipmentSlots", "int", 0, 16},
			{"Stacking", "StackBackpacks", "bool", 0, 0},
			{"Stacking", "StackOxygenTanks", "bool", 0, 0},
			{"Stacking", "StackEquipmentExpansions", "bool", 0, 0},
			{"Stacking", "StackBoots", "bool", 0, 0},
			{"Stacking", "StackJetpacks", "bool", 0, 0},
		},
	},
	{
		"config/rodikh.planetcrafter.autocrafterlimits.cfg", "autocrafterlimits",
		"2723dac54cc5c4bd5f8da915fee9cb62178a1c25bb1cf9286a599b086e841ddf",
		[]sessionConfigField{
			{"Defaults", "DefaultOutputLimitWhenEnabled", "int", 0, 1000000},
			{"Defaults", "DefaultInputThresholdWhenEnabled", "int", 0, 1000000},
			{"General", "Range", "int", 1, 500},
		},
	},
	{
		"config/Tjatja.theplanetcraftermods.CorridorsExtended.cfg", "corridorsextended", sessionCorridorsSHA,
		[]sessionConfigField{{"General", "Enabled", "bool", 0, 0}},
	},
	{
		"config/aedenthorn.StorageCustomization.cfg", "storagecustomization",
		"ec28db9cad183cfd4525b5e853e15a750557981f9a35925cad2c4f5714b06c58",
		[]sessionConfigField{
			{"General", "Enabled", "bool", 0, 0},
			{"Options", "IconScale", "float", 0.25, 2},
			{"Options", "ChestStorageSize", "int", 1, 1000},
			{"Options", "LockerStorageSize", "int", 1, 1000},
			{"Options", "Locker2StorageSize", "int", 1, 1000},
			{"Options", "WaterCollectorStorageSize", "int", 1, 1000},
			{"Options", "GoldenChestStorageSize", "int", 1, 1000},
			{"Options", "Backpack1Adds", "int", 0, 1000},
			{"Options", "Backpack2Adds", "int", 0, 1000},
			{"Options", "Backpack3Adds", "int", 0, 1000},
			{"Options", "Backpack4Adds", "int", 0, 1000},
			{"Options", "Backpack5Adds", "int", 0, 1000},
			{"Options", "Backpack6Adds", "int", 0, 1000},
			{"Options", "Backpack7Adds", "int", 0, 1000},
		},
	},
	{
		"config/aedenthorn.AutoMine.cfg", "automine",
		"42c6929bb0c946acf971c4f8f55621c508a516987ee8867db49e0f645ce669c4",
		[]sessionConfigField{
			{"General", "Enabled", "bool", 0, 0},
			{"Options", "IntervalCheck", "bool", 0, 0},
			{"Options", "CheckInterval", "float", 0.1, 3600},
			{"Options", "IncludeGrabbables", "bool", 0, 0},
			{"Options", "MaxRange", "float", 0.1, 10000},
		},
	},
	{
		craftFromContainersConfig, "craftfromcontainers", craftFromContainers072SHA,
		[]sessionConfigField{{"General", "Enabled", "bool", 0, 0}},
	},
}

// AutoCrafterLimits Reworked 1.1.0 uses the same three bounded fields.
const autoCrafterReworked110 = "99e9acb67a1d9d5dba17dd9e39b2f17e8a9915dacf46597fd457488c915b26bc"

func (s sessionConfigSchema) acceptsBuild(digest string) bool {
	return digest == s.pluginSHA256 ||
		(s.pluginID == "autocrafterlimits" && digest == autoCrafterReworked110) ||
		(s.path == inventoryStackingConfig && digest == inventoryStacking208SHA)
}

// A path-only schema is for classifying assets and checking their canonical
// structure. Use the owner-bound schema to approve values for a host or guest.
func sessionConfigForPath(name string) *sessionConfigSchema {
	for i := range sessionConfigSchemas {
		if sessionConfigSchemas[i].path == name {
			return &sessionConfigSchemas[i]
		}
	}
	return nil
}

var inventoryStacking208Fields = []sessionConfigField{
	{"General", "MaxStackSize", "int", 1, 9999},
	{"Drones", "DroneItemsPerTrip", "int", 1, 999},
	{"LaunchPlatform", "LaunchPlatformMultiRocket", "bool", 0, 0},
	{"RemoteCraft", "RemoteCraftEnabled", "bool", 0, 0},
	{"RemoteCraft", "RemoteCraftRadius", "float", 1, 500},
}

func sessionConfigForBuild(name, digest string) *sessionConfigSchema {
	schema := sessionConfigForPath(name)
	if schema == nil || !schema.acceptsBuild(digest) {
		return nil
	}
	if name == inventoryStackingConfig && digest == inventoryStacking208SHA {
		return &sessionConfigSchema{name, schema.pluginID, digest, inventoryStacking208Fields}
	}
	return schema
}

func sessionConfigOwners(files []sessionFile) map[string]string {
	owners := make(map[string]string)
	for _, file := range files {
		if id := modpackID(path.Base(file.Path)); id != "" && runtimePluginPath(file.Path) {
			owners[id] = file.SHA256
		}
	}
	return owners
}

func sessionConfigForOwner(name string, owners map[string]string) *sessionConfigSchema {
	schema := sessionConfigForPath(name)
	if schema == nil {
		return nil
	}
	return sessionConfigForBuild(name, owners[schema.pluginID])
}

type missingSessionConfigError struct {
	pluginID string
}

func (e *missingSessionConfigError) Error() string {
	return fmt.Sprintf("The host has not supplied reviewed settings for %s. Update Player Sync on the host, open the game with this profile and prepare a fresh invitation.", e.pluginID)
}

// A prelaunch snapshot may precede BepInEx generating default files. An
// actual session offer for a reviewed build must describe the host values.
// Call only after validating the manifest's entries and config ownership.
func validateSessionConfigCoverage(manifest sessionManifest) error {
	plugins := sessionConfigOwners(manifest.Files)
	configs := make(map[string]bool)
	for _, file := range manifest.Files {
		if schema := sessionConfigForPath(file.Path); schema != nil {
			configs[schema.pluginID] = true
		}
	}
	for _, schema := range sessionConfigSchemas {
		if schema.acceptsBuild(plugins[schema.pluginID]) && !configs[schema.pluginID] {
			return &missingSessionConfigError{pluginID: schema.pluginID}
		}
	}
	return nil
}

func (f sessionConfigField) canonical(value string) string {
	switch f.kind {
	case "int":
		number, err := strconv.ParseInt(value, 10, 32)
		if err == nil && float64(number) >= f.minimum && float64(number) <= f.maximum {
			return strconv.FormatInt(number, 10)
		}
	case "float":
		number, err := strconv.ParseFloat(value, 32)
		if err == nil && number >= f.minimum && number <= f.maximum {
			return strconv.FormatFloat(number, 'g', -1, 32)
		}
	case "bool":
		value = strings.ToLower(value)
		if value == "true" || value == "false" {
			return value
		}
	}
	return ""
}

// Extract gameplay settings using BepInEx section/key syntax. Render a
// deterministic file so comments, local controls and unreviewed fields never
// cross the session boundary. Values are typed scalars with explicit bounds.
func canonicalSessionConfig(schema *sessionConfigSchema, data []byte) ([]byte, error) {
	if schema == nil || len(data) == 0 || len(data) > sessionConfigLimit || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("the gameplay settings file is malformed or oversized")
	}
	type fieldKey struct{ section, key string }
	fields := make(map[fieldKey]sessionConfigField, len(schema.fields))
	for _, field := range schema.fields {
		fields[fieldKey{field.section, field.key}] = field
	}
	values := make(map[fieldKey]string, len(fields))
	var section string
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		id := fieldKey{section, strings.TrimSpace(key)}
		field, selected := fields[id]
		if !ok || !selected {
			continue
		}
		canonical := field.canonical(strings.TrimSpace(value))
		if canonical == "" || values[id] != "" {
			return nil, fmt.Errorf("review duplicate or invalid gameplay setting %s", field.key)
		}
		values[id] = canonical
	}
	var result strings.Builder
	section = ""
	for _, field := range schema.fields {
		value := values[fieldKey{field.section, field.key}]
		if value == "" {
			return nil, fmt.Errorf("gameplay setting %s is missing", field.key)
		}
		if section != field.section {
			section = field.section
			fmt.Fprintf(&result, "[%s]\n", section)
		}
		fmt.Fprintf(&result, "%s = %s\n", field.key, value)
	}
	return []byte(result.String()), nil
}
