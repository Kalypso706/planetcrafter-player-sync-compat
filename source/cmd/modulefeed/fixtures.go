package main

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
)

// The test key exists only in this process. All emitted material is public:
// signatures, manifests, public key parameters and the fixture overlay.
func writeFixtures(dir string, pairs []string, now time.Time) error {
	if len(pairs) == 0 || len(pairs)%2 != 0 || len(pairs) > 32 {
		return errors.New("fixtures require 1 to 16 DRAFT DLL pairs, with - for a revocation DLL")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	source, err := filepath.Abs(filepath.Join("internal", "livemodule", "trust.go"))
	if err != nil {
		return err
	}
	if info, err := os.Stat(source); err != nil || !info.Mode().IsRegular() {
		return errors.New("run the fixture generator from the Player Sync repository root")
	}
	key, err := rsa.GenerateKey(rand.Reader, livemodule.KeyBits)
	if err != nil {
		return errors.New("could not generate the ephemeral fixture key")
	}
	params, err := publicParameters(&key.PublicKey)
	if err != nil {
		return err
	}
	publicJSON, err := json.Marshal(params)
	if err != nil {
		return err
	}
	trust := "trust_fixture.go"
	overlay, err := json.Marshal(struct {
		Replace map[string]string
	}{Replace: map[string]string{source: filepath.Join(dir, trust)}})
	if err != nil {
		return err
	}
	files := map[string][]byte{
		"public-key.json": publicJSON,
		"overlay.json":    overlay,
		trust: []byte("// Code generated for an isolated live module test. DO NOT EDIT.\n" +
			"package livemodule\n\nvar publicKeyDER = " + strconv.Quote(params.DER) + "\n"),
	}
	for i := 0; i < len(pairs); i += 2 {
		dll := pairs[i+1]
		if dll == "-" {
			dll = ""
		}
		m, err := prepareManifest(pairs[i], dll, now)
		if err != nil {
			return err
		}
		name := fmt.Sprintf("%s-%d.manifest.json", m.ID, m.Revision)
		if _, exists := files[name]; exists {
			return errors.New("fixture identities and revisions must be distinct")
		}
		files[name], err = livemodule.Sign(m, now, key)
		if err != nil {
			return err
		}
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := writeNewFile(filepath.Join(dir, name), append(files[name], '\n')); err != nil {
			return err
		}
	}
	return nil
}
