package desktop

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"reflect"
	"strings"
	"testing"
)

func modpackCodeFixture(t *testing.T, raw string) string {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if _, err := z.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return modpackPrefix + base64.RawURLEncoding.EncodeToString(buf.Bytes())
}

func TestModpackCodeRoundTrip(t *testing.T) {
	rows := []modpackRecord{
		{ID: "example-tools", Version: "1.2.3", SHA256: strings.Repeat("a", 64)},
		{ID: "sample", SHA256: strings.Repeat("b", 64)},
	}
	code, err := encodeModpackCode(rows)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := encodeModpackCode(rows)
	if err != nil || code != repeated {
		t.Fatal("encoding must be deterministic")
	}
	actual, err := decodeModpackCode(" \n" + code + "\n")
	if err != nil || !reflect.DeepEqual(rows, actual) {
		t.Fatalf("decodeModpackCode = %+v, %v", actual, err)
	}
}

func TestModpackCodeRejectsInvalidFieldsAndBounds(t *testing.T) {
	valid := `{"id":"sample","version":"1.2.3","sha256":"` + strings.Repeat("a", 64) + `"}`
	cases := map[string]string{
		"duplicate field":       `[` + strings.Replace(valid, `"id":`, `"id":"sample","id":`, 1) + `]`,
		"entry URL":             `[` + strings.Replace(valid, `"id":`, `"url":"https://example.test","id":`, 1) + `]`,
		"invalid version":       `[` + strings.Replace(valid, `"1.2.3"`, `"file:///path"`, 1) + `]`,
		"null version":          `[` + strings.Replace(valid, `"1.2.3"`, "null", 1) + `]`,
		"nonportable ID":        `[` + strings.Replace(valid, `"sample"`, `"../sample"`, 1) + `]`,
		"mixed-case ID":         `[` + strings.Replace(valid, `"sample"`, `"Sample"`, 1) + `]`,
		"Windows reserved ID":   `[` + strings.Replace(valid, `"sample"`, `"con.ext"`, 1) + `]`,
		"bad checksum":          `[` + strings.Replace(valid, strings.Repeat("a", 64), "abc123", 1) + `]`,
		"duplicate ID":          `[` + valid + "," + valid + `]`,
		"unsorted":              `[` + valid + "," + strings.Replace(valid, `"sample"`, `"other"`, 1) + `]`,
		"trailing JSON":         `[` + valid + `]null`,
		"empty":                 "[]",
		"too many rows":         `[` + strings.Repeat(valid+",", modpackMaxEntries) + valid + `]`,
		"decompressed too long": `[` + valid + `]` + strings.Repeat(" ", modpackMaxJSON),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeModpackCode(modpackCodeFixture(t, raw)); err == nil {
				t.Fatal("accepted invalid modpack code")
			}
		})
	}
	prefixOnly := modpackPrefix + strings.Repeat("A", modpackMaxCode)
	if _, err := decodeModpackCode(prefixOnly); err == nil {
		t.Fatal("accepted an oversized compressed code")
	}
	good := modpackCodeFixture(t, "["+valid+"]")
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(good, modpackPrefix))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeModpackCode(modpackPrefix + base64.RawURLEncoding.EncodeToString(append(data, data...))); err == nil {
		t.Fatal("accepted a second gzip stream")
	}
}
