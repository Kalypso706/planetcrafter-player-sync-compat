package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"planetcrafter-player-sync/internal/desktopupdate"
	"planetcrafter-player-sync/internal/registry"
)

const (
	seedVariable = "PLAYER_SYNC_SIGNING_SEED"
	maxManifest  = 64 << 10
	usage        = "usage: registryctl sign < unsigned.json > signed.json\n" +
		"       registryctl sign-desktop <version> <asset-directory> > signed-desktop.json"
)

func readAddon(in io.Reader) (registry.Addon, error) {
	data, err := io.ReadAll(io.LimitReader(in, maxManifest+1))
	if err != nil {
		return registry.Addon{}, err
	}
	if len(data) > maxManifest {
		return registry.Addon{}, errors.New("unsigned manifest exceeds 64 KiB")
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var input registry.Addon
	if err := decoder.Decode(&input); err != nil {
		return registry.Addon{}, err
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return registry.Addon{}, errors.New("expected a single JSON object")
	}
	if input.Signature != "" {
		return registry.Addon{}, errors.New("input manifest already contains a signature")
	}
	return input, nil
}

func run(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, err := fmt.Fprintln(out, usage)
		return err
	}
	signAddon := len(args) == 1 && args[0] == "sign"
	signDesktop := len(args) == 3 && args[0] == "sign-desktop"
	if !signAddon && !signDesktop {
		return errors.New(usage)
	}
	value := strings.TrimSpace(os.Getenv(seedVariable))
	if len(value) != base64.StdEncoding.EncodedLen(ed25519.SeedSize) {
		return fmt.Errorf("%s must contain a base64 Ed25519 seed", seedVariable)
	}
	seed, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || len(seed) != ed25519.SeedSize {
		return fmt.Errorf("%s must contain a base64 Ed25519 seed", seedVariable)
	}
	defer clear(seed)
	key := ed25519.NewKeyFromSeed(seed)
	defer clear(key)
	if signDesktop {
		feed, err := desktopupdate.BuildFeed(args[1], args[2])
		if err != nil {
			return err
		}
		signed, err := desktopupdate.Sign(feed, key)
		if err != nil {
			return err
		}
		if err := signed.Verify(); err != nil {
			return errors.New("desktop feed signing key does not match the embedded public key")
		}
		return json.NewEncoder(out).Encode(signed)
	}
	addon, err := readAddon(in)
	if err != nil {
		return err
	}
	signed, err := registry.Sign(addon, key)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(signed)
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
