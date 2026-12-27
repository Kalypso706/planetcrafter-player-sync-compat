package profilevault

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestManagerHistoryRecordsObservedChanges(t *testing.T) {
	before, after := sampleDocument(), sampleDocument()
	observation := time.Unix(1800000000, 0)
	mods := after.Profiles[0].Mods
	mods[0].Installed = 1
	mods[0].ManagerEnabled = 1
	mods[1].ManagerEnabled = 1
	mods[1].Version = "1.0.3"
	mods[1].SHA256 = strings.Repeat("c", 64)
	mods[1].ManagerPackage = "package:nexus-124"
	mods[1].Settings[1].Value = "901234567"
	newInstall := mods[0]
	newInstall.ID = "package:nexus-124"
	newInstall.Installed = 2
	newInstall.ManagerEnabled = 2
	after.Profiles[0].Mods = append(mods, newInstall)

	history := History{}
	count, err := history.Append(marshalFixture(t, before), marshalFixture(t, after), observation)
	if err != nil || count != 3 || len(history.Entries) != 3 {
		t.Fatalf("change tracking counted %d rows, %v", count, err)
	}
	removed, updated, installed := history.Entries[0], history.Entries[1], history.Entries[2]
	if removed.Installed == nil || *removed.Installed != (StateChange{Before: 2, After: 1}) ||
		removed.ManagerEnabled == nil || removed.ManagerEnabled.After != 1 {
		t.Fatal("explicit removal or disable evidence missing")
	}
	if updated.Version == nil || updated.Version.After != "1.0.3" || updated.SHA256 == nil ||
		updated.ManagerPackage == nil || !updated.SettingsChanged || updated.ObservedAt != observation.UnixMilli() {
		t.Fatal("updated build or settings metadata missing")
	}
	if installed.Installed == nil || *installed.Installed != (StateChange{Before: 0, After: 2}) {
		t.Fatal("new mod installation not observed")
	}
	encoded, err := history.Encode()
	if err != nil || bytes.Contains(encoded, []byte("901234567")) || bytes.Contains(encoded, []byte("MaxSize")) {
		t.Fatal("history disclosed setting values or names")
	}
}

func TestManagerHistorySkipsUnprovenChanges(t *testing.T) {
	for _, change := range []struct {
		name string
		edit func(*document, *document)
	}{
		{"omitted mod", func(_, after *document) { after.Profiles[0].Mods = after.Profiles[0].Mods[:1] }},
		{"unknown status", func(_, after *document) { after.Profiles[0].Mods[0].Installed = 0 }},
		{"unknown prior evidence", func(before, _ *document) { before.Profiles[0].Mods[0].Installed = 0 }},
		{"withheld build", func(_, after *document) {
			after.Profiles[0].Mods[1].Version = ""
			after.Profiles[0].Mods[1].SHA256 = ""
			after.Profiles[0].Mods[1].ManagerPackage = ""
		}},
		{"withheld enabled state", func(_, after *document) { after.Profiles[0].Mods[0].ManagerEnabled = 0 }},
		{"omitted profile", func(_, after *document) { after.Profiles = []profile{} }},
		{"new profile baseline", func(before, _ *document) { before.Profiles = []profile{} }},
		{"runtime and setting order", func(_, after *document) {
			p := &after.Profiles[0]
			p.ObservedAt++
			p.Mods[1].Loaded = 1
			p.Mods[1].ObservedAt++
			p.Mods[1].Settings[0], p.Mods[1].Settings[1] = p.Mods[1].Settings[1], p.Mods[1].Settings[0]
			p.Mods[1].Settings[1].Section = "GENERAL"
			p.Mods[1].Settings[1].Key = "enabled"
		}},
		{"temporary", func(before, after *document) {
			before.Profiles[0].Manager = "temporary"
			after.Profiles[0].Manager = "temporary"
			after.Profiles[0].Mods[0].Installed = 1
		}},
		{"guest", func(before, after *document) {
			before.Profiles[0].Manager = "guest"
			after.Profiles[0].Manager = "guest"
			after.Profiles[0].Mods[0].Installed = 1
		}},
		{"older snapshot", func(_, after *document) {
			after.Profiles[0].ObservedAt--
			after.Profiles[0].Mods[0].Installed = 1
			for i := range after.Profiles[0].Mods {
				after.Profiles[0].Mods[i].ObservedAt--
			}
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
			before, after := sampleDocument(), sampleDocument()
			change.edit(&before, &after)
			history := History{}
			n, err := history.Append(marshalFixture(t, before), marshalFixture(t, after), time.Now())
			if err != nil || n != 0 || len(history.Entries) != 0 {
				t.Fatal("unproven change logged", n, err)
			}
		})
	}
}

func TestManagerHistoryLimits(t *testing.T) {
	before, after := sampleDocument(), sampleDocument()
	after.Profiles[0].Mods = nil
	// Add enough distinct installed packages in one scan to exercise eviction.
	for i := range MaxHistoryEntries + 10 {
		m := before.Profiles[0].Mods[0]
		m.ID = fmt.Sprintf("package:%d", i)
		after.Profiles[0].Mods = append(after.Profiles[0].Mods, m)
	}
	history := History{}
	count, err := history.Append(marshalFixture(t, before), marshalFixture(t, after), time.Now())
	if err != nil || count != MaxHistoryEntries+10 || len(history.Entries) != MaxHistoryEntries ||
		history.Discarded != 10 || history.Entries[0].ModID != "package:10" {
		t.Fatal("entry limit did not retain newest changes")
	}
	version := strings.Repeat("v", 79)
	packageID := "package:" + strings.Repeat("p", 160)
	for i := range history.Entries {
		m := &history.Entries[i]
		m.Version = &BuildChange{Before: version, After: version}
		m.ManagerPackage = &BuildChange{Before: packageID, After: packageID}
		m.SHA256 = &BuildChange{Before: strings.Repeat("a", 64), After: strings.Repeat("c", 64)}
	}
	encoded, err := history.Encode()
	if err != nil || len(encoded) > MaxHistoryBytes || history.Discarded <= 10 ||
		history.Entries[len(history.Entries)-1].ModID != fmt.Sprintf("package:%d", MaxHistoryEntries+9) {
		t.Fatal("byte limit did not retain newest changes")
	}
}
