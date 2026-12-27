// Command module_pin validates both representations of the same public key
// before either release binary embeds it. Never accept extra key material.
package main

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		fail()
	}
	data, err := os.ReadFile(os.Args[1])
	var pin struct {
		DER []byte `json:"der"`
		N   []byte `json:"n"`
		E   []byte `json:"e"`
	}
	if err != nil || len(data) > 2048 || json.Unmarshal(data, &pin) != nil {
		fail()
	}
	canonical, err := json.Marshal(pin)
	if err != nil || !bytes.Equal(bytes.TrimSpace(data), canonical) {
		fail()
	}
	parsed, err := x509.ParsePKIXPublicKey(pin.DER)
	key, ok := parsed.(*rsa.PublicKey)
	if err != nil || !ok || key.N.BitLen() != 3072 || key.E != 65537 ||
		!bytes.Equal(key.N.Bytes(), pin.N) || !bytes.Equal(pin.E, []byte{1, 0, 1}) {
		fail()
	}
	fmt.Println(base64.StdEncoding.EncodeToString(pin.DER))
}

func fail() {
	fmt.Fprintln(os.Stderr, "Expected a public key from modulefeed -public-key.")
	os.Exit(1)
}
