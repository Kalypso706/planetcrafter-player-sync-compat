// Command recipefeed signs and verifies live Player Sync behavior recipes.
package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"planetcrafter-player-sync/internal/liverecipe"
)

const seedEnvironment = "PLAYER_SYNC_SESSION_SIGNING_SEED"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	in := flag.String("in", "", "canonical recipe draft to sign")
	out := flag.String("out", "", "new signed recipe file")
	verify := flag.String("verify", "", "authenticate a signed recipe and check its deadline")
	flag.Parse()
	if flag.NArg() != 0 || (*verify != "" && (*in != "" || *out != "")) ||
		(*verify == "" && (*in == "" || *out == "")) {
		return errors.New("use recipefeed -in DRAFT -out ENVELOPE or recipefeed -verify ENVELOPE")
	}
	now := time.Now()
	if *verify != "" {
		data, err := readRecipe(*verify)
		if err != nil {
			return err
		}
		r, err := liverecipe.Verify(data, now)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(os.Stdout, "%s revision %d %s\n", r.ID, r.Revision, liverecipe.Digest(r))
		return err
	}
	data, err := readRecipe(*in)
	if err != nil {
		return err
	}
	r, err := liverecipe.ParseDraft(data, now)
	if err != nil {
		return err
	}
	seed, err := base64.StdEncoding.Strict().DecodeString(os.Getenv(seedEnvironment))
	os.Unsetenv(seedEnvironment)
	if err != nil || len(seed) != ed25519.SeedSize {
		clear(seed)
		return errors.New("PLAYER_SYNC_SESSION_SIGNING_SEED requires a base64-encoded 32-byte seed")
	}
	key := ed25519.NewKeyFromSeed(seed)
	clear(seed)
	defer clear(key)
	signed, err := liverecipe.Sign(r, now, key)
	if err != nil {
		return err
	}
	if _, err := liverecipe.Verify(signed, now); err != nil {
		return errors.New("recipe signing key differs from the embedded session release key")
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(append(signed, '\n'))
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return errors.Join(err, os.Remove(*out))
	}
	return nil
}

func readRecipe(name string) ([]byte, error) {
	info, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > liverecipe.MaxBytes {
		return nil, errors.New("recipe input must be a regular file within the size limit")
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("recipe input changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, liverecipe.MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > liverecipe.MaxBytes {
		return nil, errors.New("recipe input exceeds the size limit")
	}
	return data, nil
}
