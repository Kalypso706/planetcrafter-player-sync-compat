package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"planetcrafter-player-sync/internal/repair"
)

const seedVariable = "PLAYER_SYNC_SIGNING_SEED"

func privateKey() (ed25519.PrivateKey, error) {
	raw := strings.TrimSpace(os.Getenv(seedVariable))
	if len(raw) != base64.StdEncoding.EncodedLen(ed25519.SeedSize) {
		return nil, fmt.Errorf("%s must contain a base64 Ed25519 seed", seedVariable)
	}
	seed, err := base64.StdEncoding.Strict().DecodeString(raw)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s must contain a base64 Ed25519 seed", seedVariable)
	}
	defer clear(seed)
	return ed25519.NewKeyFromSeed(seed), nil
}

func readDLL(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > repair.MaxDLL {
		return nil, fmt.Errorf("%s must be a regular DLL within the size limit", path)
	}
	return io.ReadAll(io.LimitReader(file, repair.MaxDLL+1))
}

func sign(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("patchctl sign", flag.ContinueOnError)
	var patch repair.Patch
	flags.StringVar(&patch.ID, "id", "", "Unique repair ID")
	flags.StringVar(&patch.Mod, "mod", "", "Installed DLL basename")
	flags.StringVar(&patch.Version, "version", "", "Original mod version")
	flags.StringVar(&patch.Notes, "notes", "", "Public release notes")
	flags.StringVar(&patch.PR, "pr", "", "Upstream pull request URL")
	beforePath := flags.String("before", "", "Path to original DLL")
	afterPath := flags.String("after", "", "Path to repaired DLL")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *beforePath == "" || *afterPath == "" || flags.NArg() != 0 {
		return errors.New("provide the original and repaired DLL paths using -before and -after")
	}
	key, err := privateKey()
	if err != nil {
		return err
	}
	defer clear(key)
	before, err := readDLL(*beforePath)
	if err != nil {
		return err
	}
	after, err := readDLL(*afterPath)
	if err != nil {
		return err
	}
	patch, err = repair.Sign(patch, before, after, key)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(patch)
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: patchctl key | patchctl sign -h")
	}
	switch args[0] {
	case "key":
		if len(args) != 1 {
			return errors.New("usage: patchctl key")
		}
		key, err := privateKey()
		if err != nil {
			return err
		}
		defer clear(key)
		_, err = fmt.Fprintln(out, base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
		return err
	case "sign":
		return sign(args[1:], out)
	default:
		return errors.New("usage: patchctl key | patchctl sign -h")
	}
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
