package desktop

import (
	"reflect"
	"strings"
	"testing"
)

func TestPackProfileCodeRolesAndLegacyImport(t *testing.T) {
	digest := strings.Repeat("a", 64)
	items := []packItem{
		{ID: "zeta", Version: "2.0.0", SHA256: digest, Role: "host-only"},
		{ID: "beta", Version: "1.1.0", SHA256: digest, Role: "optional"},
		{ID: "alpha", SHA256: digest, Role: "required"},
		{ID: "ignored", SHA256: digest, Role: "excluded"},
	}
	code, err := encodePackCode(items)
	if err != nil || !strings.HasPrefix(code, packRolePrefix) {
		t.Fatalf("encodePackCode failed: %v", err)
	}
	decoded, err := decodePackCode(code + "\n")
	expect := []packItem{items[2], items[1], items[3], items[0]}
	if err != nil || !reflect.DeepEqual(decoded, expect) || items[0].ID != "zeta" {
		t.Fatalf("unexpected round trip %+v, %v", decoded, err)
	}
	legacy, err := encodeModpackCode([]modpackRecord{{ID: "example", Version: "1.2.0", SHA256: digest}})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err = decodePackCode(legacy)
	if err != nil || len(decoded) != 1 || decoded[0] != (packItem{ID: "example", Version: "1.2.0", SHA256: digest, Role: "required"}) {
		t.Fatalf("unexpected legacy import %+v, %v", decoded, err)
	}
}

func TestPackProfileCodeRejectsUnexpectedFieldsAndOversize(t *testing.T) {
	valid := `{"id":"example","version":"","sha256":"` + strings.Repeat("f", 64) + `","role":"optional"}`
	cases := map[string]string{
		"wrong role":       "[" + strings.Replace(valid, "optional", "disabled", 1) + "]",
		"duplicate role":   "[" + strings.Replace(valid, `"role":`, `"role":"excluded","role":`, 1) + "]",
		"missing role":     "[" + strings.Replace(valid, `,"role":"optional"`, "", 1) + "]",
		"metadata":         `{"profile":"Hidden Name","items":[` + valid + "]}",
		"path":             "[" + strings.Replace(valid, `"id":`, `"path":"local/path","id":`, 1) + "]",
		"empty":            "[]",
		"overflow":         "[" + valid + "]" + strings.Repeat(" ", modpackMaxJSON),
		"too many items":   "[" + strings.Repeat(valid+",", modpackMaxEntries) + valid + "]",
		"trailing content": "[" + valid + "]true",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			code := strings.Replace(modpackCodeFixture(t, raw), modpackPrefix, packRolePrefix, 1)
			if _, err := decodePackCode(code); err == nil {
				t.Fatal("accepted invalid profile code")
			}
		})
	}
	if _, err := decodePackCode(packRolePrefix + strings.Repeat("X", modpackMaxCode)); err == nil {
		t.Fatal("accepted an oversized profile code")
	}
}
