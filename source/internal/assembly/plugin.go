package assembly

import (
	"bytes"
	"encoding/binary"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Plugin describes the BepInEx attributes declared on one type.
type Plugin struct {
	GUID, Name, Version string
	Dependencies        []Dependency
	Incompatibilities   []string
}

// Dependency declares a plugin GUID and an optional minimum version.
type Dependency struct {
	GUID, MinimumVersion string
	Soft                 bool
}

type attributeKind uint8

const (
	otherAttribute attributeKind = iota
	pluginAttribute
	dependencyAttribute
	incompatibilityAttribute
)

type typeAttribute struct {
	kind             attributeKind
	signature, value uint32 // Blob heap indexes
}

const maxBepInExAttributes = 4096

// Metadata returns declared BepInEx plugin identities and constraints without
// loading the assembly. Companion libraries return an empty result. Unsupported
// constructors or malformed data on plugin types cause an error.
func Metadata(data []byte) ([]Plugin, error) {
	m, err := readAssemblyTables(data)
	if err != nil {
		return nil, err
	}
	attributes := make(map[uint32][]typeAttribute)
	var pluginTypes []uint32
	count := 0
	err = m.walkTypeAttributes(func(typeID uint32, attr typeAttribute) error {
		count++
		if count > maxBepInExAttributes {
			return errMetadata
		}
		attributes[typeID] = append(attributes[typeID], attr)
		if attr.kind == pluginAttribute {
			pluginTypes = append(pluginTypes, typeID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(pluginTypes) == 0 {
		return nil, nil
	}
	sort.Slice(pluginTypes, func(i, j int) bool { return pluginTypes[i] < pluginTypes[j] })
	seen := make(map[string]bool, len(pluginTypes))
	plugins := make([]Plugin, 0, len(pluginTypes))
	for i, typeID := range pluginTypes {
		if i > 0 && pluginTypes[i-1] == typeID {
			return nil, errMetadata
		}
		var plugin Plugin
		for _, attr := range attributes[typeID] {
			if !m.decodePluginAttribute(attr, &plugin) {
				return nil, errMetadata
			}
		}
		guid := strings.ToLower(plugin.GUID)
		if seen[guid] {
			return nil, errMetadata
		}
		seen[guid] = true
		plugins = append(plugins, plugin)
	}
	return plugins, nil
}

const cliString byte = 0x0e
const cliValueType byte = 0x11

func (m *tables) decodePluginAttribute(attr typeAttribute, p *Plugin) bool {
	value := m.blob(attr.value)
	if len(value) < 4 || binary.LittleEndian.Uint16(value) != 1 {
		return false
	}
	args := attributeArgs{data: value[2:]}
	guid := args.readString()
	if !validPluginGUID(guid) {
		return false
	}
	sig := m.blob(attr.signature)
	switch attr.kind {
	case pluginAttribute:
		if !bytes.Equal(sig, []byte{0x20, 3, 1, cliString, cliString, cliString}) {
			return false
		}
		name, version := args.readString(), args.readString()
		if strings.TrimSpace(name) == "" || !validPluginVersion(version) {
			return false
		}
		p.GUID, p.Name, p.Version = guid, name, version
	case dependencyAttribute:
		dep, ok := m.decodeDependency(guid, sig, &args)
		if !ok {
			return false
		}
		p.Dependencies = append(p.Dependencies, dep)
	case incompatibilityAttribute:
		if !bytes.Equal(sig, []byte{0x20, 1, 1, cliString}) {
			return false
		}
		p.Incompatibilities = append(p.Incompatibilities, guid)
	default:
		return false
	}
	// The supported BepInEx constructors use fixed arguments and no named
	// arguments. A truncated value or extra data cannot prove a constraint.
	return !args.invalid && bytes.Equal(args.data, []byte{0, 0})
}

func (m *tables) decodeDependency(guid string, sig []byte, args *attributeArgs) (Dependency, bool) {
	dep := Dependency{GUID: guid}
	// ECMA-335 II.23.2.2. These constructors are instance methods with
	// a void return and a dependency GUID string as the first argument.
	if len(sig) < 4 || sig[0] != 0x20 || sig[2] != 1 || sig[3] != cliString {
		return dep, false
	}
	count := sig[1]
	tail := sig[4:]
	if count == 1 {
		return dep, len(tail) == 0
	}
	if count >= 2 && len(tail) > 0 && tail[0] == cliString {
		dep.MinimumVersion = args.readString()
		if dep.MinimumVersion != "" && !validPluginVersion(dep.MinimumVersion) {
			return dep, false
		}
		tail = tail[1:]
		count--
	}
	if count == 1 {
		return dep, len(tail) == 0
	}
	if count != 2 || !m.validDependencyFlags(tail) || len(args.data) < 4 {
		return dep, false
	}
	const hardFlag, softFlag = 1, 2
	flags := binary.LittleEndian.Uint32(args.data)
	args.data = args.data[4:]
	dep.Soft = flags&hardFlag == 0
	return dep, flags&^uint32(hardFlag|softFlag) == 0
}

func (m *tables) validDependencyFlags(signature []byte) bool {
	if len(signature) < 2 || signature[0] != cliValueType {
		return false
	}
	encoded, n := compressedUint(signature[1:])
	if n == 0 || n+1 != len(signature) {
		return false
	}
	var row []byte
	var nameOffset int
	switch encoded & 3 {
	case 0:
		row, nameOffset = m.row(typeDefTable, encoded>>2), 4
	case 1:
		nameOffset = m.codedWidth(2, 0, 26, 35, 1)
		row = m.row(typeRefTable, encoded>>2)
	}
	return row != nil && m.matchesString(readIndex(row[nameOffset:], m.stringSize), "DependencyFlags")
}

type attributeArgs struct {
	data    []byte
	invalid bool
}

func (a *attributeArgs) readString() string {
	n, prefix := compressedUint(a.data)
	if prefix == 0 || n > 4096 || n > uint32(len(a.data)-prefix) {
		a.invalid = true
		return ""
	}
	value := a.data[prefix : prefix+int(n)]
	a.data = a.data[prefix+int(n):]
	if !utf8.Valid(value) {
		a.invalid = true
		return ""
	}
	for _, r := range string(value) {
		if unicode.IsControl(r) {
			a.invalid = true
			return ""
		}
	}
	return string(value)
}

func validPluginGUID(id string) bool {
	if id == "" || len(id) > 256 {
		return false
	}
	for _, c := range []byte(id) {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}

func validPluginVersion(version string) bool {
	if len(version) > 64 {
		return false
	}
	parts := strings.Split(version, ".")
	if len(parts) < 2 || len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		if _, err := strconv.ParseUint(part, 10, 31); err != nil {
			return false
		}
	}
	return true
}
