package assembly

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMetadataPluginAttributes(t *testing.T) {
	attributes := []metadataFixtureAttribute{
		{1, "BepInDependency", []byte{0x20, 2, 1, 0x0e, 0x0e}, stringsAttribute("other.versioned", "1.2.3")},
		{1, "BepInPlugin", []byte{0x20, 3, 1, 0x0e, 0x0e, 0x0e}, stringsAttribute("some.plugin", "Example", "5.0.1")},
		{1, "BepInDependency", []byte{0x20, 2, 1, 0x0e, 0x11, 9}, []byte{1, 0, 4, 's', 'o', 'f', 't', 2, 0, 0, 0, 0, 0}},
		{1, "BepInDependency", []byte{0x20, 2, 1, 0x0e, 0x11, 9}, []byte{1, 0, 4, 'h', 'a', 'r', 'd', 1, 0, 0, 0, 0, 0}},
		{2, "BepInDependency", []byte{0x20, 1, 1, 0x0e}, stringsAttribute("for.second.plugin")},
		{1, "BepInIncompatibility", []byte{0x20, 1, 1, 0x0e}, stringsAttribute("another.plugin")},
		{2, "BepInPlugin", []byte{0x20, 3, 1, 0x0e, 0x0e, 0x0e}, stringsAttribute("second.plugin", "Other Example", "2.0.1")},
	}
	want := []Plugin{
		{GUID: "some.plugin", Name: "Example", Version: "5.0.1", Dependencies: []Dependency{
			{GUID: "other.versioned", MinimumVersion: "1.2.3"}, {GUID: "soft", Soft: true}, {GUID: "hard"},
		}, Incompatibilities: []string{"another.plugin"}},
		{GUID: "second.plugin", Name: "Other Example", Version: "2.0.1", Dependencies: []Dependency{{GUID: "for.second.plugin"}}},
	}
	for _, pe64 := range []bool{false, true} {
		data := metadataFixture(t, attributes, pe64)
		got, err := Metadata(data)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("PE64=%v Metadata returned (%+v, %v)", pe64, got, err)
		}
	}
}

func TestMetadataRejectsAmbiguousOrMalformedPlugin(t *testing.T) {
	plugin := metadataFixtureAttribute{1, "BepInPlugin", []byte{0x20, 3, 1, 0x0e, 0x0e, 0x0e}, stringsAttribute("some.plugin", "Example", "5.0.1")}
	second := plugin
	second.onType = 2
	for _, test := range []struct {
		name  string
		extra metadataFixtureAttribute
	}{
		{name: "second marker on same class", extra: plugin},
		{name: "duplicate GUID", extra: second},
		{name: "malformed constraint", extra: metadataFixtureAttribute{1, "BepInDependency", []byte{0x20, 2, 1, 0x0e, 0x11, 9}, stringsAttribute("missing.flags")}},
		{name: "unrecognized signature", extra: metadataFixtureAttribute{1, "BepInIncompatibility", []byte{0x20, 1, 1, 0x08}, stringsAttribute("another.plugin")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, err := Metadata(metadataFixture(t, []metadataFixtureAttribute{plugin, test.extra}, false)); len(got) > 0 || err == nil {
				t.Fatalf("Metadata returned (%+v, %v)", got, err)
			}
		})
	}
}

func TestMetadataCompanions(t *testing.T) {
	dependencyOnly := metadataFixtureAttribute{1, "BepInDependency", []byte{0x20, 1, 1, 0x0e}, stringsAttribute("unused.plugin")}
	if got, err := Metadata(metadataFixture(t, []metadataFixtureAttribute{dependencyOnly}, false)); len(got) > 0 || err != nil {
		t.Fatalf("Metadata returned (%+v, %v)", got, err)
	}
}

func TestMetadataRealAssemblies(t *testing.T) {
	for _, test := range []struct {
		env  string
		want bool
	}{
		{"PLAYER_SYNC_TEST_PLUGIN", true},
		{"PLAYER_SYNC_TEST_COMPANION", false},
	} {
		t.Run(test.env, func(t *testing.T) {
			name := os.Getenv(test.env)
			if name == "" {
				t.Skip("no local assembly path configured")
			}
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			plugins, err := Metadata(data)
			if err != nil || (len(plugins) > 0) != test.want {
				t.Fatalf("Metadata %s returned (%+v, %v)", filepath.Base(name), plugins, err)
			}
			if filepath.Base(name) == "PlayerSyncPlugin.dll" {
				if len(plugins) != 1 || plugins[0].GUID != "local.planetcrafter.playersync" ||
					!reflect.DeepEqual(plugins[0].Dependencies, []Dependency{{GUID: "modconfmenu"}}) {
					t.Fatalf("unexpected Player Sync declarations %+v", plugins)
				}
			}
		})
	}
}

func FuzzMetadata(f *testing.F) {
	f.Add(fixtureDLL(3, 3, false))
	f.Add(fixtureDLL(0, 3, true))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = Metadata(data)
	})
}

type metadataFixtureAttribute struct {
	onType      uint16
	typeName    string
	signature   []byte
	constructor []byte
}

func stringsAttribute(values ...string) []byte {
	data := []byte{1, 0}
	for _, s := range values {
		data = append(data, byte(len(s)))
		data = append(data, s...)
	}
	return append(data, 0, 0)
}

func metadataFixture(t *testing.T, attrs []metadataFixtureAttribute, pe64 bool) []byte {
	t.Helper()
	m, err := readAssemblyTables(fixtureDLL(0, 3, pe64))
	if err != nil {
		t.Fatal(err)
	}
	short := binary.LittleEndian.AppendUint16
	text := append([]byte(nil), m.strings...)
	blobs := append([]byte(nil), m.blobs...)
	putString := func(s string) uint16 {
		idx := uint16(len(text))
		text = append(text, s...)
		text = append(text, 0)
		return idx
	}
	putBlob := func(data []byte) uint16 {
		idx := uint16(len(blobs))
		blobs = append(blobs, byte(len(data)))
		blobs = append(blobs, data...)
		return idx
	}
	putRow := func(table int, row []byte) uint16 {
		m.contents[table] = append(append([]byte(nil), m.contents[table]...), row...)
		m.rows[table]++
		return uint16(m.rows[table])
	}
	putRow(typeRefTable, short(short(short(nil, 6), putString("DependencyFlags")), 13))
	for _, attr := range attrs {
		typeRID := putRow(typeRefTable, short(short(short(nil, 6), putString(attr.typeName)), 13))
		memberRID := putRow(memberRefTable, short(short(short(nil, typeRID<<3|1), 21), putBlob(attr.signature)))
		putRow(attributeTable, short(short(short(nil, attr.onType<<5|3), memberRID<<3|3), putBlob(attr.constructor)))
	}
	tables := make([]byte, 24)
	tables[4] = 2
	tables[7] = 1
	var valid uint64
	for i, rows := range m.rows {
		if rows > 0 {
			valid |= uint64(1) << i
			tables = binary.LittleEndian.AppendUint32(tables, rows)
		}
	}
	binary.LittleEndian.PutUint64(tables[8:], valid)
	for _, contents := range m.contents {
		tables = append(tables, contents...)
	}
	return fixtureImage(tables, text, blobs, pe64)
}
