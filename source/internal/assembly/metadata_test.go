package assembly

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestInspect(t *testing.T) {
	for _, test := range []struct {
		name   string
		site   uint16
		kind   uint16
		pe64   bool
		want   bool
		broken bool
	}{
		{name: "plugin PE32", site: 3, kind: 3, want: true},
		{name: "plugin PE32+", site: 3, kind: 3, pe64: true, want: true},
		{name: "local attribute type", site: 3, kind: 2, want: true},
		{name: "assembly annotation", site: 14, kind: 3},
		{name: "unused type reference", kind: 3},
		{name: "invalid target", site: 31, kind: 3, broken: true},
		{name: "invalid constructor", site: 3, kind: 4, broken: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := fixtureDLL(test.site, test.kind, test.pe64)
			if !HasManagedMetadata(data) {
				t.Fatal("fixture should have a CLI metadata header")
			}
			if got, err := Inspect(data); got != test.want || (err != nil) != test.broken {
				t.Fatalf("Inspect returned (%v, %v)", got, err)
			}
		})
	}
}

func TestInspectRejectsInvalidMetadata(t *testing.T) {
	dll := fixtureDLL(3, 3, false)
	for _, test := range []struct {
		name string
		data []byte
	}{
		{name: "native bytes", data: []byte("MZ without CLI metadata")},
		{name: "truncated image", data: dll[:len(dll)-1]},
		{name: "invalid metadata stream", data: bytes.Replace(dll, []byte("#~"), []byte("#-"), 1)},
		{name: "invalid attribute blob", data: bytes.Replace(dll, []byte{7, 1, 0, 0xff, 0xff, 0xff, 0, 0}, []byte{7, 2, 0, 0xff, 0xff, 0xff, 0, 0}, 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, err := Inspect(test.data); got || err == nil {
				t.Fatalf("Inspect returned (%v, %v)", got, err)
			}
		})
	}
}

// Local validation can check the shipped bridge and a real companion without
// adding proprietary game or third-party assemblies to the repository.
func TestInspectRealAssemblies(t *testing.T) {
	fixtures := []struct {
		env  string
		want bool
	}{
		{"PLAYER_SYNC_TEST_PLUGIN", true},
		{"PLAYER_SYNC_TEST_COMPANION", false},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.env, func(t *testing.T) {
			path := os.Getenv(fixture.env)
			if path == "" {
				t.Skip("no local assembly path configured")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := Inspect(data); err != nil || got != fixture.want {
				t.Fatalf("Inspect %s returned (%v, %v)", filepath.Base(path), got, err)
			}
		})
	}
}

func FuzzInspect(f *testing.F) {
	f.Add(fixtureDLL(3, 3, false))
	f.Add(fixtureDLL(0, 3, true))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = Inspect(data)
	})
}

// fixtureDLL uses a single PE section and small CLI indexes. The metadata
// includes a BepInPlugin TypeRef even when nothing applies the attribute.
func fixtureDLL(parentTag, ctorTag uint16, pe64 bool) []byte {
	put16, put64 := binary.LittleEndian.PutUint16, binary.LittleEndian.PutUint64
	short := binary.LittleEndian.AppendUint16
	strings := []byte("\x00BepInPlugin\x00BepInEx\x00.ctor\x00Fixture\x00")
	module := make([]byte, 10)
	put16(module[2:], 27)
	typeRef := short(short(short(nil, 6), 1), 13)
	typeDef := make([]byte, 28)
	put16(typeDef[4:], 27)
	put16(typeDef[10:], 1)
	put16(typeDef[12:], 1)
	put16(typeDef[18:], 1)
	put16(typeDef[20:], 13)
	put16(typeDef[24:], 1)
	put16(typeDef[26:], 1)
	method := make([]byte, 14)
	put16(method[8:], 21)
	put16(method[10:], 9)
	put16(method[12:], 1)
	member := short(short(short(nil, 9), 21), 9)
	attr := short(short(short(nil, 1<<5|parentTag), 1<<3|ctorTag), 1)
	assembly := make([]byte, 22)
	put16(assembly[18:], 27)
	assemblyRef := make([]byte, 20)
	put16(assemblyRef[14:], 13)
	type block struct {
		table uint
		count uint32
		bytes []byte
	}
	blocks := []block{
		{moduleTable, 1, module},
		{typeRefTable, 1, typeRef},
		{typeDefTable, 2, typeDef},
		{methodDefTable, 1, method},
		{memberRefTable, 1, member},
	}
	if parentTag != 0 {
		blocks = append(blocks, block{attributeTable, 1, attr})
	}
	blocks = append(blocks, block{assemblyTable, 1, assembly}, block{35, 1, assemblyRef})
	tables := make([]byte, 24)
	tables[4] = 2
	tables[7] = 1
	var valid uint64
	for _, b := range blocks {
		valid |= 1 << b.table
		tables = binary.LittleEndian.AppendUint32(tables, b.count)
	}
	put64(tables[8:], valid)
	for _, b := range blocks {
		tables = append(tables, b.bytes...)
	}
	blobs := []byte{0, 7, 1, 0, 0xff, 0xff, 0xff, 0, 0, 6, 0x20, 3, 1, 0x0e, 0x0e, 0x0e}
	return fixtureImage(tables, strings, blobs, pe64)
}

func fixtureImage(tables, strings, blobs []byte, pe64 bool) []byte {
	put16, put32 := binary.LittleEndian.PutUint16, binary.LittleEndian.PutUint32
	metadata := make([]byte, 32)
	copy(metadata, "BSJB")
	put16(metadata[4:], 1)
	put16(metadata[6:], 1)
	put32(metadata[12:], 12)
	copy(metadata[16:], "v4.0.30319")
	put16(metadata[30:], 3)
	offset := 32 + 12 + 20 + 16
	for _, stream := range []struct {
		name string
		data []byte
	}{{"#~", tables}, {"#Strings", strings}, {"#Blob", blobs}} {
		metadata = binary.LittleEndian.AppendUint32(metadata, uint32(offset))
		metadata = binary.LittleEndian.AppendUint32(metadata, uint32(len(stream.data)))
		nameSize := (len(stream.name) + 4) &^ 3
		var name [12]byte
		copy(name[:], stream.name)
		metadata = append(metadata, name[:nameSize]...)
		offset += (len(stream.data) + 3) &^ 3
	}
	for _, data := range [][]byte{tables, strings, blobs} {
		metadata = append(metadata, data...)
		for len(metadata)%4 != 0 {
			metadata = append(metadata, 0)
		}
	}
	const peOffset, sectionOffset, metadataOffset, sectionRVA = 64, 512, 584, 4096
	image := make([]byte, metadataOffset+len(metadata))
	copy(image, "MZ")
	put32(image[60:], peOffset)
	copy(image[peOffset:], "PE\x00\x00")
	put16(image[peOffset+6:], 1)
	put16(image[peOffset+22:], 0x2000)
	optional := image[peOffset+24:]
	magic, directoryOffset := uint16(0x10b), 96
	if pe64 {
		magic, directoryOffset = 0x20b, 112
	}
	optionalSize := directoryOffset + 16*8
	put16(image[peOffset+20:], uint16(optionalSize))
	put16(optional, magic)
	put32(optional[directoryOffset-4:], 16)
	put32(optional[directoryOffset+14*8:], sectionRVA)
	put32(optional[directoryOffset+14*8+4:], 72)
	section := optional[optionalSize:]
	put32(section[12:], sectionRVA)
	put32(section[16:], uint32(len(image)-sectionOffset))
	put32(section[20:], sectionOffset)
	put32(image[sectionOffset:], 72)
	put32(image[sectionOffset+8:], sectionRVA+72)
	put32(image[sectionOffset+12:], uint32(len(metadata)))
	copy(image[metadataOffset:], metadata)
	return image
}
