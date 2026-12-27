package desktop

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

type friendSettingField struct {
	section string
	key     string
	kind    string
	max     int
}

type friendSettingFile struct {
	title  string
	file   string
	fields []friendSettingField
}

// Share only the gameplay fields exposed by the in-game session settings review.
// Values always come from the selected profile's saved configuration.
var friendSettingFiles = []friendSettingFile{
	{"Rover Gears", "local.planetcrafter.rovergears.cfg", []friendSettingField{
		{"General", "Enabled", "bool", 0},
		{"General", "RequireTransmissionChip", "bool", 0},
		{"Speed", "LowPercent", "int", 200},
		{"Speed", "TrailPercent", "int", 200},
		{"Speed", "FullPercent", "int", 200},
		{"Speed", "OverdrivePercent", "int", 200},
	}},
	{"Inventory Stacking", "com.frozenshtoldts.inventorystacking.cfg", []friendSettingField{
		{"General", "MaxStackSize", "int", 9999},
		{"Drones", "DroneItemsPerTrip", "int", 100000},
		{"LaunchPlatform", "LaunchPlatformMultiRocket", "bool", 0},
		{"RemoteCraft", "RemoteCraftEnabled", "bool", 0},
		{"RemoteCraft", "RemoteCraftRadius", "decimal", 500},
	}},
}

func (f friendSettingField) value(s string) string {
	switch f.kind {
	case "bool":
		switch strings.ToLower(s) {
		case "true", "false":
			return strings.ToLower(s)
		}
	case "int":
		n, err := strconv.Atoi(s)
		if err == nil && n >= 1 && n <= f.max {
			return strconv.Itoa(n)
		}
	case "decimal":
		n, err := strconv.ParseFloat(s, 32)
		if err == nil && n >= 1 && n <= float64(f.max) {
			return strconv.FormatFloat(n, 'f', -1, 32)
		}
	}
	return ""
}

func (f friendSettingFile) caption(field friendSettingField) string {
	return f.title + " · " + field.key
}

func friendSettings(root *os.Root) (string, error) {
	if err := configDirectory(root, "config"); err != nil {
		return "", errors.New("could not read the saved settings directory")
	}
	var lines []string
	for _, file := range friendSettingFiles {
		raw, found, err := readF7File(root, "config/"+file.file, 64<<10)
		if err != nil {
			return "", errors.New("a supported settings file could not be read")
		}
		if !found {
			continue
		}
		values := make(map[friendSettingField]string)
		section := ""
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
				section = strings.TrimSpace(line[1 : len(line)-1])
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			for _, field := range file.fields {
				if field.section == section && field.key == strings.TrimSpace(key) {
					values[field] = field.value(strings.TrimSpace(value))
					break
				}
			}
		}
		for _, field := range file.fields {
			if value := values[field]; value != "" {
				lines = append(lines, file.caption(field)+" = "+value)
			}
		}
	}
	if len(lines) == 0 {
		return "", errors.New("no supported gameplay settings were found in this profile")
	}
	return strings.Join(lines, "\n"), nil
}

func validFriendSettings(s string) bool {
	if s == "" || len(s) > 2048 {
		return false
	}
	fields := make(map[string]friendSettingField)
	for _, file := range friendSettingFiles {
		for _, field := range file.fields {
			fields[file.caption(field)] = field
		}
	}
	for _, line := range strings.Split(s, "\n") {
		label, value, ok := strings.Cut(line, " = ")
		field, known := fields[label]
		if !ok || !known || value == "" || field.value(value) != value {
			return false
		}
		delete(fields, label)
	}
	return true
}
