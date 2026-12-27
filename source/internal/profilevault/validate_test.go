package profilevault

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func sampleDocument() document {
	build := strings.Repeat("b", 64)
	return document{
		Schema:        1,
		SupportAccess: true,
		Profiles: []profile{{
			ID: strings.Repeat("a", 64), Manager: "vortex",
			ObservedAt: 1700000002000, LastPlayedAt: 1700000001000,
			Mods: []mod{
				{
					ID: "package:nexus-123", Package: true, Installed: 2, ManagerEnabled: 2,
					ObservedAt: 1700000002000, Reason: "unknown", ReasonSource: "unknown", Settings: []setting{},
				},
				{
					ID: "example.totaltokens", Version: "1.0.2", SHA256: build,
					ManagerPackage: "package:nexus-123",
					Installed:      2, ManagerEnabled: 2, Loaded: 2, Active: 1, Enabled: 1,
					ObservedAt: 1700000002000, LastUsedAt: 1700000001000,
					Reason: "preference", ReasonSource: "manual",
					Settings: []setting{
						{Section: "General", Key: "Enabled", Type: "bool", Value: "false"},
						{Section: "General", Key: "MaxSize", Type: "number", Value: "18446744073709551615"},
					},
					LastUsed: &usedState{
						At: 1700000001000, Version: "1.0.1", SHA256: build, Active: 2, Enabled: 2,
						Settings: []setting{{Section: "General", Key: "Enabled", Type: "bool", Value: "true"}},
					},
				},
			},
		}},
	}
}

func marshalFixture(t *testing.T, doc document) []byte {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestValidateAcceptsNewOwnerAndPrivateRoster(t *testing.T) {
	for _, payload := range [][]byte{
		[]byte("{ \"profiles\": [], \"supportAccess\": true, \"schema\": 1 }"),
		marshalFixture(t, sampleDocument()),
	} {
		if err := Validate(payload); err != nil {
			t.Fatalf("valid roster was rejected: %v", err)
		}
	}
}

func TestValidateRejectsUnknownDuplicateAndNullFields(t *testing.T) {
	raw := string(marshalFixture(t, sampleDocument()))
	for _, test := range []struct {
		name        string
		old         string
		replacement string
	}{
		{"missing consent", `"supportAccess":true,`, ""},
		{"consent withheld", `"supportAccess":true`, `"supportAccess":false`},
		{"ambiguous consent", `"supportAccess":true`, `"supportAccess":false,"supportAccess":true`},
		{"case alias", `"schema":1`, `"Schema":1`},
		{"unknown profile name", `"manager":"vortex"`, `"manager":"vortex","name":"private profile"`},
		{"escaped duplicate", `"manager":"vortex"`, `"manager":"vortex","man\u0061ger":"manual"`},
		{"missing disabled evidence", `"enabled":1,`, ""},
		{"null roster", `"profiles":[`, `"profiles":null,"unknown":[`},
		{"null settings", `"settings":[]`, `"settings":null`},
		{"null optional history time", `"lastUsedAt":1700000001000`, `"lastUsedAt":null`},
		{"string state", `"installed":2`, `"installed":"2"`},
		{"floating state", `"installed":2`, `"installed":2.0`},
		{"extra setting metadata", `"value":"true"`, `"value":"true","description":"path"`},
		{"trailing value", raw, raw + "[]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !strings.Contains(raw, test.old) {
				t.Fatal("test did not modify its fixture")
			}
			if err := Validate([]byte(strings.Replace(raw, test.old, test.replacement, 1))); err == nil {
				t.Fatal("unexpectedly accepted invalid shape")
			}
		})
	}
}

func TestValidateRejectsInvalidRelationsAndBounds(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*document)
	}{
		{"plaintext profile name", func(d *document) { d.Profiles[0].ID = "private profile" }},
		{"invalid manager reference", func(d *document) { d.Profiles[0].Mods[1].ManagerPackage = "nexus-124" }},
		{"duplicate mod ID", func(d *document) {
			d.Profiles[0].Mods = append(d.Profiles[0].Mods, d.Profiles[0].Mods[1])
		}},
		{"invalid tri-state", func(d *document) { d.Profiles[0].Mods[1].Loaded = 3 }},
		{"reason inferred from error only", func(d *document) {
			d.Profiles[0].Mods[1].Reason = "error"
			d.Profiles[0].Mods[1].ReasonSource = "nearby-log"
		}},
		{"disabled reason for active mod", func(d *document) {
			d.Profiles[0].Mods[1].Active = 2
			d.Profiles[0].Mods[1].Enabled = 2
		}},
		{"mismatched history timestamp", func(d *document) {
			d.Profiles[0].Mods[1].LastUsed.At++
		}},
		{"unsupported timestamp", func(d *document) { d.Profiles[0].ObservedAt = latestTimestamp + 1 }},
		{"case duplicate setting", func(d *document) {
			m := &d.Profiles[0].Mods[1]
			m.Settings = append(m.Settings, setting{Section: "GENERAL", Key: "enabled", Type: "bool", Value: "true"})
		}},
		{"too many profiles", func(d *document) {
			d.Profiles = make([]profile, MaxProfiles+1)
			for i := range d.Profiles {
				d.Profiles[i] = profile{ID: fmt.Sprintf("%064x", i), Manager: "manual", ObservedAt: 1, Mods: []mod{}}
			}
		}},
		{"too many settings across rows", func(d *document) {
			for i := range MaxSettingsPerProfile {
				m := &d.Profiles[0].Mods[0]
				m.Settings = append(m.Settings, setting{Section: "General", Key: fmt.Sprintf("Enabled%d", i), Type: "bool", Value: "true"})
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := sampleDocument()
			test.change(&doc)
			if err := Validate(marshalFixture(t, doc)); err == nil {
				t.Fatal("unexpectedly accepted invalid state")
			}
		})
	}
	if Validate(make([]byte, MaxBytes+1)) == nil {
		t.Fatal("oversized document accepted")
	}
}

func TestAllowedSetting(t *testing.T) {
	for _, s := range []setting{
		{Section: "General", Key: "Enabled", Type: "bool", Value: "true"},
		{Section: "General", Key: "Inventory Size", Type: "number", Value: "18446744073709551615"},
		{Section: "Display", Key: "Transparency", Type: "number", Value: "-.25E-2"},
		{Section: "Mode", Key: "Style", Type: "choice", Value: "Compact"},
		{Section: "Control", Key: "Speed", Type: "binding", Value: "<Gamepad>/buttonSouth"},
		{Section: "Control", Key: "Speed", Type: "binding", Value: "LeftControl + A"},
		{Section: "Control", Key: "Speed", Type: "binding", Value: "A + LeftShift"},
		{Section: "Control", Key: "Speed", Type: "binding", Value: "<Keyboard>/f24"},
		{Section: "Control", Key: "Speed", Type: "binding", Value: "<Mouse>/scroll/up"},
	} {
		if !AllowedSetting(s.Section, s.Key, s.Type, s.Value) {
			t.Errorf("rejected valid setting %#v", s)
		}
	}
	for _, s := range []setting{
		{Section: "Network", Key: "Join Code", Type: "number", Value: "123456"},
		{Section: "Private Token", Key: "Buffer", Type: "number", Value: "123456"},
		{Section: "General", Key: "Home Folder", Type: "text", Value: "/fixture/here"},
		{Section: "/fixture/here", Key: "Enabled", Type: "bool", Value: "true"},
		{Section: "General", Key: "Mode", Type: "choice", Value: "Abc123Def456"},
		{Section: "Control", Key: "Hotkey", Type: "binding", Value: "<Keyboard>/fixture-file"},
		{Section: "Control", Key: "Hotkey", Type: "binding", Value: "A + B"},
		{Section: "Control", Key: "Hotkey", Type: "binding", Value: "F25"},
		{Section: "General", Key: "Enabled", Type: "bool", Value: " true"},
		{Section: "Display", Key: "Opacity", Type: "number", Value: "1e999"},
	} {
		if AllowedSetting(s.Section, s.Key, s.Type, s.Value) {
			t.Errorf("accepted unsupported setting %#v", s)
		}
	}
}
