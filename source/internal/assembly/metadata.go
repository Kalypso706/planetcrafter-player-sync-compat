// Package assembly reads CLI metadata without loading or executing assemblies.
package assembly

import (
	"bytes"
	"encoding/binary"
	"errors"
	"sort"
)

var errMetadata = errors.New("assembly metadata is malformed or unsupported")

const (
	moduleTable       = 0
	typeRefTable      = 1
	typeDefTable      = 2
	methodDefTable    = 6
	memberRefTable    = 10
	attributeTable    = 12
	assemblyTable     = 32
	fileTable         = 38
	metadataTables    = 45
	maxInspectionSize = 64 << 20
)

// Inspect reports whether a type declares BepInEx.BepInPlugin in a managed DLL
// with standard optimized metadata. An error leaves the DLL unclassified.
// This describes declarations. It does not check provenance or runtime loads.
func Inspect(data []byte) (plugin bool, err error) {
	m, err := readAssemblyTables(data)
	if err != nil {
		return false, err
	}
	return m.inspect()
}

func readAssemblyTables(data []byte) (*tables, error) {
	if len(data) > maxInspectionSize {
		return nil, errMetadata
	}
	streams, err := metadataStreams(managedMetadata(data))
	if err != nil {
		return nil, err
	}
	return readTables(streams["#~"], streams["#Strings"], streams["#Blob"])
}

func metadataStreams(data []byte) (map[string][]byte, error) {
	if len(data) < 20 || string(data[:4]) != "BSJB" {
		return nil, errMetadata
	}
	versionLength := binary.LittleEndian.Uint32(data[12:])
	header := 16 + uint64(versionLength)
	if versionLength == 0 || versionLength%4 != 0 || header+4 > uint64(len(data)) {
		return nil, errMetadata
	}
	streamCount := binary.LittleEndian.Uint16(data[header+2:])
	if streamCount == 0 || streamCount > 32 {
		return nil, errMetadata
	}
	header += 4
	firstOffset := uint64(len(data))
	streams := make(map[string][]byte, streamCount)
	var ranges [32][2]uint64
	for i := range streamCount {
		entry := localPESpan(data, header, 8)
		if entry == nil {
			return nil, errMetadata
		}
		offset := uint64(binary.LittleEndian.Uint32(entry))
		size := uint64(binary.LittleEndian.Uint32(entry[4:]))
		header += 8
		nameLength := bytes.IndexByte(data[header:min(header+32, uint64(len(data)))], 0)
		if nameLength <= 0 || localPESpan(data, offset, size) == nil || offset%4 != 0 {
			return nil, errMetadata
		}
		name := string(data[header : header+uint64(nameLength)])
		header += uint64((nameLength + 4) &^ 3)
		if _, exists := streams[name]; exists || name == "#-" {
			return nil, errMetadata
		}
		end := offset + size
		for _, span := range ranges[:i] {
			if size != 0 && span[0] != span[1] && offset < span[1] && span[0] < end {
				return nil, errMetadata
			}
		}
		ranges[i] = [2]uint64{offset, end}
		firstOffset = min(firstOffset, offset)
		streams[name] = data[offset:end]
	}
	if firstOffset < header {
		return nil, errMetadata
	}
	return streams, nil
}

type tables struct {
	contents                       [metadataTables][]byte
	rows                           [metadataTables]uint32
	widths                         [metadataTables]int
	stringSize, guidSize, blobSize int
	strings, blobs                 []byte
}

func readTables(data, strings, blobs []byte) (*tables, error) {
	if len(data) < 24 || len(strings) == 0 || strings[0] != 0 || strings[len(strings)-1] != 0 ||
		len(blobs) == 0 || blobs[0] != 0 || data[4] != 2 || data[5] != 0 || data[6]&^7 != 0 {
		return nil, errMetadata
	}
	m := &tables{strings: strings, blobs: blobs}
	m.stringSize = 2 + 2*int(data[6]&1)
	m.guidSize = 2 + 2*int((data[6]>>1)&1)
	m.blobSize = 2 + 2*int((data[6]>>2)&1)
	valid := binary.LittleEndian.Uint64(data[8:])
	if valid>>metadataTables != 0 {
		return nil, errMetadata
	}
	data = data[24:]
	for i := range m.rows {
		if valid&(1<<i) != 0 {
			if len(data) < 4 {
				return nil, errMetadata
			}
			m.rows[i] = binary.LittleEndian.Uint32(data)
			data = data[4:]
		}
	}
	// Edit-and-continue pointer tables require the unoptimized stream.
	if m.rows[moduleTable] != 1 || m.rows[assemblyTable] != 1 || m.rows[typeDefTable] == 0 ||
		valid&(1<<3|1<<5|1<<7|1<<19|1<<22|1<<30|1<<31) != 0 {
		return nil, errMetadata
	}
	m.setWidths()
	for i, count := range m.rows {
		n := uint64(count) * uint64(m.widths[i])
		if n > uint64(len(data)) {
			return nil, errMetadata
		}
		m.contents[i] = data[:n]
		data = data[n:]
	}
	// Types in additional modules are outside this file's metadata.
	for i := uint32(1); i <= m.rows[fileTable]; i++ {
		if binary.LittleEndian.Uint32(m.row(fileTable, i))&1 == 0 {
			return nil, errMetadata
		}
	}
	return m, nil
}

func (m *tables) codedWidth(tagBits int, tables ...int) int {
	for _, table := range tables {
		if m.rows[table] >= 1<<(16-tagBits) {
			return 4
		}
	}
	return 2
}

func (m *tables) indexWidth(table int) int { return m.codedWidth(0, table) }

var attributeTargets = [...]int{6, 4, 1, 2, 8, 9, 10, 0, 14, 23, 20, 17, 26, 27, 32, 35, 38, 39, 40, 42, 44, 43}

func (m *tables) attributeTargetWidth() int {
	return m.codedWidth(5, attributeTargets[:]...)
}

// Row widths in table order, ECMA-335 II.22 and II.24.
func (m *tables) setWidths() {
	s, g, b := m.stringSize, m.guidSize, m.blobSize
	index, coded := m.indexWidth, m.codedWidth
	typeDefOrRef := coded(2, 2, 1, 27)
	methodDefOrRef := coded(1, 6, 10)
	m.widths = [metadataTables]int{
		2 + s + 3*g,                  // Module
		coded(2, 0, 26, 35, 1) + 2*s, // TypeRef
		4 + 2*s + typeDefOrRef + index(4) + index(6), // TypeDef
		index(4),                          // FieldPtr
		2 + s + b,                         // Field
		index(6),                          // MethodPtr
		8 + s + b + index(8),              // MethodDef
		index(8),                          // ParamPtr
		4 + s,                             // Param
		index(2) + typeDefOrRef,           // InterfaceImpl
		coded(3, 2, 1, 26, 6, 27) + s + b, // MemberRef
		2 + coded(2, 4, 8, 23) + b,        // Constant
		m.attributeTargetWidth() + coded(3, 6, 10) + b, // CustomAttribute
		coded(1, 4, 8) + b,                 // FieldMarshal
		2 + coded(2, 2, 6, 32) + b,         // DeclSecurity
		6 + index(2),                       // ClassLayout
		4 + index(4),                       // FieldLayout
		b,                                  // StandAloneSig
		index(2) + index(20),               // EventMap
		index(20),                          // EventPtr
		2 + s + typeDefOrRef,               // Event
		index(2) + index(23),               // PropertyMap
		index(23),                          // PropertyPtr
		2 + s + b,                          // Property
		2 + index(6) + coded(1, 20, 23),    // MethodSemantics
		index(2) + 2*methodDefOrRef,        // MethodImpl
		s,                                  // ModuleRef
		b,                                  // TypeSpec
		2 + coded(1, 4, 6) + s + index(26), // ImplMap
		4 + index(4),                       // FieldRVA
		8,                                  // ENCLog
		4,                                  // ENCMap
		16 + b + 2*s,                       // Assembly
		4,                                  // AssemblyProcessor
		12,                                 // AssemblyOS
		12 + 2*b + 2*s,                     // AssemblyRef
		4 + index(35),                      // AssemblyRefProcessor
		12 + index(35),                     // AssemblyRefOS
		4 + s + b,                          // File
		8 + 2*s + coded(2, 38, 35, 39),     // ExportedType
		8 + s + coded(2, 38, 35, 39),       // ManifestResource
		2 * index(2),                       // NestedClass
		4 + coded(1, 2, 6) + s,             // GenericParam
		methodDefOrRef + b,                 // MethodSpec
		index(42) + typeDefOrRef,           // GenericParamConstraint
	}
}

func readIndex(data []byte, size int) uint32 {
	if size == 2 {
		return uint32(binary.LittleEndian.Uint16(data))
	}
	return binary.LittleEndian.Uint32(data)
}

func (m *tables) row(table int, rid uint32) []byte {
	if rid == 0 || rid > m.rows[table] {
		return nil
	}
	width := m.widths[table]
	offset := int(rid-1) * width
	return m.contents[table][offset : offset+width]
}

func (m *tables) matchesString(index uint32, value string) bool {
	return bytes.HasPrefix(localPESpan(m.strings, uint64(index), uint64(len(value)+1)), []byte(value+"\x00"))
}

func (m *tables) inspect() (bool, error) {
	found := false
	err := m.walkTypeAttributes(func(_ uint32, attr typeAttribute) error {
		if attr.kind == pluginAttribute {
			if !m.validAttributeBlob(attr.value) {
				return errMetadata
			}
			found = true
		}
		return nil
	})
	return found && err == nil, err
}

func (m *tables) walkTypeAttributes(visit func(uint32, typeAttribute) error) error {
	// MethodList slices are sorted, including classes with no methods.
	var previousMethod uint32
	for rid := uint32(1); rid <= m.rows[typeDefTable]; rid++ {
		start := m.methodStart(rid)
		if start == 0 || start < previousMethod || start > m.rows[methodDefTable]+1 {
			return errMetadata
		}
		previousMethod = start
	}
	parentWidth, ctorWidth := m.attributeTargetWidth(), m.codedWidth(3, methodDefTable, memberRefTable)
	for rid := uint32(1); rid <= m.rows[attributeTable]; rid++ {
		row := m.row(attributeTable, rid)
		parent := readIndex(row, parentWidth)
		if parent&31 >= uint32(len(attributeTargets)) || m.row(attributeTargets[parent&31], parent>>5) == nil {
			return errMetadata
		}
		if parent&31 != 3 {
			continue // The attribute is on a member or assembly.
		}
		attr, err := m.attributeConstructor(readIndex(row[parentWidth:], ctorWidth))
		if err != nil {
			return err
		}
		if attr.kind != otherAttribute {
			attr.value = readIndex(row[parentWidth+ctorWidth:], m.blobSize)
			if err := visit(parent>>5, attr); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *tables) methodStart(typeRID uint32) uint32 {
	row := m.row(typeDefTable, typeRID)
	width := m.indexWidth(methodDefTable)
	return readIndex(row[len(row)-width:], width)
}

func (m *tables) attributeConstructor(kind uint32) (typeAttribute, error) {
	var attr typeAttribute
	rid := kind >> 3
	var ownerRow []byte
	var offset int
	switch kind & 7 {
	case 2: // MethodDef (attribute type declared in this assembly)
		row := m.row(methodDefTable, rid)
		if row == nil || !m.matchesString(readIndex(row[8:], m.stringSize), ".ctor") {
			return attr, errMetadata
		}
		owner := sort.Search(int(m.rows[typeDefTable]), func(i int) bool {
			return m.methodStart(uint32(i)+1) > rid
		})
		ownerRow = m.row(typeDefTable, uint32(owner))
		offset = 4
		attr.signature = readIndex(row[8+m.stringSize:], m.blobSize)
	case 3: // MemberRef (attribute type normally declared in BepInEx)
		row := m.row(memberRefTable, rid)
		width := m.codedWidth(3, 2, 1, 26, 6, 27)
		if row == nil || !m.matchesString(readIndex(row[width:], m.stringSize), ".ctor") {
			return attr, errMetadata
		}
		parent := readIndex(row, width)
		switch parent & 7 {
		case 0:
			ownerRow = m.row(typeDefTable, parent>>3)
			offset = 4
		case 1:
			ownerRow = m.row(typeRefTable, parent>>3)
			offset = m.codedWidth(2, 0, 26, 35, 1)
		}
		attr.signature = readIndex(row[width+m.stringSize:], m.blobSize)
	}
	if ownerRow == nil {
		return attr, errMetadata
	}
	name := readIndex(ownerRow[offset:], m.stringSize)
	namespace := readIndex(ownerRow[offset+m.stringSize:], m.stringSize)
	if name == 0 || name >= uint32(len(m.strings)) || namespace >= uint32(len(m.strings)) {
		return attr, errMetadata
	}
	if m.matchesString(namespace, "BepInEx") {
		switch {
		case m.matchesString(name, "BepInPlugin"):
			attr.kind = pluginAttribute
		case m.matchesString(name, "BepInDependency"):
			attr.kind = dependencyAttribute
		case m.matchesString(name, "BepInIncompatibility"):
			attr.kind = incompatibilityAttribute
		}
	}
	return attr, nil
}

func (m *tables) validAttributeBlob(index uint32) bool {
	blob := m.blob(index)
	return len(blob) >= 4 && binary.LittleEndian.Uint16(blob) == 1
}

func (m *tables) blob(index uint32) []byte {
	if index == 0 || index >= uint32(len(m.blobs)) {
		return nil
	}
	blob := m.blobs[index:]
	size, prefix := compressedUint(blob)
	if prefix == 0 || size > uint32(len(blob)-prefix) {
		return nil
	}
	return blob[prefix : prefix+int(size)]
}

// CLI metadata encodes blob lengths and some integers in one, two or four bytes.
func compressedUint(data []byte) (uint32, int) {
	if len(data) == 0 {
		return 0, 0
	}
	switch {
	case data[0]&0x80 == 0:
		return uint32(data[0]), 1
	case data[0]&0xc0 == 0x80 && len(data) >= 2:
		return uint32(binary.BigEndian.Uint16(data) & 0x3fff), 2
	case data[0]&0xe0 == 0xc0 && len(data) >= 4:
		return binary.BigEndian.Uint32(data) & 0x1fffffff, 4
	default:
		return 0, 0
	}
}
