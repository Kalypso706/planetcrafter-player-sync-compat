// Command sessionfeed signs the desktop assets of a Player Sync session release.
package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"

	"planetcrafter-player-sync/internal/desktopupdate"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	version := flag.String("version", "", "version in the two portable session ZIPs")
	dir := flag.String("dir", "", "folder containing the two portable session ZIPs")
	publicKey := flag.Bool("public-key", false, "print the public half of the configured signing key")
	flag.Parse()
	if flag.NArg() != 0 || (*publicKey && (*version != "" || *dir != "")) ||
		(!*publicKey && (!desktopupdate.IsVersion(*version) || *dir == "")) {
		return errors.New("use sessionfeed -version X.Y.Z -dir ZIP_DIRECTORY or sessionfeed -public-key")
	}
	seed, err := base64.StdEncoding.Strict().DecodeString(os.Getenv("PLAYER_SYNC_SESSION_SIGNING_SEED"))
	os.Unsetenv("PLAYER_SYNC_SESSION_SIGNING_SEED")
	if err != nil || len(seed) != ed25519.SeedSize {
		clear(seed)
		return errors.New("PLAYER_SYNC_SESSION_SIGNING_SEED requires a base64-encoded 32-byte seed")
	}
	key := ed25519.NewKeyFromSeed(seed)
	clear(seed)
	defer clear(key)
	pub := key.Public().(ed25519.PublicKey)
	if *publicKey {
		_, err = fmt.Fprintln(os.Stdout, base64.StdEncoding.EncodeToString(pub))
		return err
	}
	want, err := base64.StdEncoding.Strict().DecodeString(desktopupdate.SessionPublicKey)
	if err != nil || !bytes.Equal(want, pub) {
		return errors.New("session release key differs from the embedded verification key")
	}
	feed, err := desktopupdate.BuildSessionFeed(*version, *dir)
	if err != nil {
		return err
	}
	feed, err = desktopupdate.Sign(feed, key)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(feed)
}
