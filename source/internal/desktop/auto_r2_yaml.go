package desktop

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Replacing only these scalar spans preserves unrelated package rows, fields,
// comments and newline style. The second decode verifies the resulting record.
func replaceR2BridgeRecord(raw []byte, old, next r2BootstrapRecord) ([]byte, error) {
	record, err := findR2BridgeRecord(raw, old)
	if err != nil {
		return nil, err
	}
	version := r2YAMLFields(record["versionNumber"])
	fields := []struct {
		node  *yaml.Node
		value string
	}{
		{record["name"], next.Name},
		{record["description"], next.Description},
		{version["major"], strconv.Itoa(next.Version.Major)},
		{version["minor"], strconv.Itoa(next.Version.Minor)},
		{version["patch"], strconv.Itoa(next.Version.Patch)},
	}
	type replacement struct {
		start, end int
		value      string
	}
	var edits []replacement
	lines := []int{0}
	for i, b := range raw {
		if b == '\n' {
			lines = append(lines, i+1)
		}
	}
	for _, f := range fields {
		if f.node == nil {
			return nil, errR2BridgeRecords
		}
		if f.node.Value == f.value {
			continue
		}
		start, end, err := r2YAMLScalarSpan(raw, lines, f.node)
		if err != nil {
			return nil, err
		}
		edits = append(edits, replacement{start, end, f.value})
	}
	slices.SortFunc(edits, func(a, b replacement) int { return a.start - b.start })
	var edited bytes.Buffer
	position := 0
	for _, edit := range edits {
		if edit.start < position {
			return nil, errR2BridgeRecords
		}
		edited.Write(raw[position:edit.start])
		edited.WriteString(edit.value)
		position = edit.end
	}
	edited.Write(raw[position:])
	if _, err := findR2BridgeRecord(edited.Bytes(), next); err != nil {
		return nil, err
	}
	return edited.Bytes(), nil
}

var errR2BridgeRecords = errors.New("The mod manager package record could not be verified. Review the Player Sync bridge in the selected profile.")

func findR2BridgeRecord(raw []byte, expected r2BootstrapRecord) (map[string]*yaml.Node, error) {
	var document, extra yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	if decoder.Decode(&document) != nil || decoder.Decode(&extra) != io.EOF ||
		document.Kind != yaml.DocumentNode || len(document.Content) != 1 ||
		document.Content[0].Kind != yaml.SequenceNode {
		return nil, errR2BridgeRecords
	}
	var match map[string]*yaml.Node
	for _, row := range document.Content[0].Content {
		fields := r2YAMLFields(row)
		name := fields["name"]
		if name == nil || name.Kind != yaml.ScalarNode || name.Tag != "!!str" {
			return nil, errR2BridgeRecords
		}
		key := strings.ToLower(name.Value)
		if !strings.HasPrefix(key, "playersync-bridge_") && key != "supere989-planetcrafterplayersync" {
			continue
		}
		if match != nil || name.Value != expected.Name {
			return nil, errR2BridgeRecords
		}
		var record r2BootstrapRecord
		if row.Decode(&record) != nil || !sameR2BridgeRecord(record, expected) {
			return nil, errR2BridgeRecords
		}
		match = fields
	}
	if match == nil {
		return nil, errR2BridgeRecords
	}
	return match, nil
}

func sameR2BridgeRecord(a, b r2BootstrapRecord) bool {
	return a.ManifestVersion == b.ManifestVersion && a.Name == b.Name && a.Author == b.Author &&
		a.WebsiteURL == b.WebsiteURL && a.DisplayName == b.DisplayName && a.Description == b.Description &&
		a.GameVersion == b.GameVersion && a.NetworkMode == b.NetworkMode && a.PackageType == b.PackageType &&
		a.InstallMode == b.InstallMode && a.Version == b.Version && a.Enabled == b.Enabled &&
		a.OnlineSource == b.OnlineSource && slices.Equal(a.Loaders, b.Loaders) &&
		slices.Equal(a.Dependencies, b.Dependencies) && slices.Equal(a.Incompatibilities, b.Incompatibilities) &&
		slices.Equal(a.OptionalDependencies, b.OptionalDependencies)
}

func r2YAMLFields(node *yaml.Node) map[string]*yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode || node.Anchor != "" || len(node.Content)%2 != 0 {
		return nil
	}
	result := make(map[string]*yaml.Node)
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || result[key.Value] != nil ||
			value.Kind == yaml.AliasNode || value.Anchor != "" {
			return nil
		}
		result[key.Value] = value
	}
	return result
}

func r2YAMLScalarSpan(raw []byte, lines []int, node *yaml.Node) (int, int, error) {
	if node.Kind != yaml.ScalarNode || node.Line < 1 || node.Line > len(lines) || node.Column < 1 ||
		strings.ContainsAny(node.Value, "\r\n") {
		return 0, 0, errR2BridgeRecords
	}
	i := lines[node.Line-1]
	for column := 1; column < node.Column; column++ {
		if i >= len(raw) || raw[i] == '\n' {
			return 0, 0, errR2BridgeRecords
		}
		_, width := utf8.DecodeRune(raw[i:])
		i += width
	}
	switch node.Style {
	case 0:
	case yaml.SingleQuotedStyle, yaml.DoubleQuotedStyle:
		quote := byte('\'')
		if node.Style == yaml.DoubleQuotedStyle {
			quote = '"'
		}
		if i+len(node.Value)+1 >= len(raw) || raw[i] != quote || raw[i+len(node.Value)+1] != quote {
			return 0, 0, errR2BridgeRecords
		}
		i++
	default:
		return 0, 0, errR2BridgeRecords
	}
	end := i + len(node.Value)
	if end > len(raw) || string(raw[i:end]) != node.Value {
		return 0, 0, errR2BridgeRecords
	}
	return i, end, nil
}
