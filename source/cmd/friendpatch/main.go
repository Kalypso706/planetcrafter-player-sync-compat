// Command friendpatch signs a reviewed support update for one exact installed
// Planet Crafter plugin build.
package main

import (
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
)

const signingKeyEnvironment = "PLAYER_SYNC_MODULE_SIGNING_KEY"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	pluginID := flag.String("plugin", "", "target BepInEx plugin ID")
	previous := flag.String("previous-dll", "", "exact installed DLL build that the patch may replace")
	archive := flag.String("zip", "", "reviewed replacement mod ZIP")
	output := flag.String("out", "", "new signed support patch ZIP")
	deadline := flag.String("expires", "", "approval expiry in RFC3339")
	flag.Parse()
	if *pluginID == "" || *deadline == "" || flag.NArg() != 0 ||
		!fileExtension(*previous, ".dll") || !fileExtension(*archive, ".zip") || !fileExtension(*output, ".zip") {
		return errors.New("usage: friendpatch -plugin PLUGIN_ID -previous-dll OLD.dll -zip MOD.zip -expires RFC3339 -out PATCH.zip")
	}
	expires, err := time.Parse(time.RFC3339, *deadline)
	if err != nil {
		return errors.New("expiry must use RFC3339")
	}
	now := time.Now()
	if expires.Unix() <= now.Unix() {
		return errors.New("expiry must be in the future")
	}
	baseDLL, err := readInput(*previous)
	if err != nil {
		return fmt.Errorf("read previous DLL: %w", err)
	}
	baseDigest := sha256.Sum256(baseDLL)
	modZIP, err := readInput(*archive)
	if err != nil {
		return fmt.Errorf("read mod ZIP: %w", err)
	}
	key, err := signingKey()
	if err != nil {
		return err
	}
	patch, err := livemodule.SignFriendPatch(*pluginID, hex.EncodeToString(baseDigest[:]), modZIP, expires.Unix(), now, key)
	if err != nil {
		return err
	}
	return writePatch(*output, patch)
}

func fileExtension(name, extension string) bool {
	return strings.EqualFold(filepath.Ext(name), extension)
}

func readInput(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > livemodule.MaxFriendPatchBytes {
		return nil, errors.New("input must be a nonempty regular file within the delivery size limit")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("input changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, livemodule.MaxFriendPatchBytes+1))
	if err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil || int64(len(data)) != info.Size() || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return nil, errors.New("input changed while reading")
	}
	return data, nil
}

func signingKey() (*rsa.PrivateKey, error) {
	invalid := errors.New(signingKeyEnvironment + " requires a base64 PKCS#8 RSA-3072 key with exponent 65537")
	value := os.Getenv(signingKeyEnvironment)
	_ = os.Unsetenv(signingKeyEnvironment)
	if len(value) == 0 || len(value) > livemodule.MaxBytes {
		return nil, invalid
	}
	der, err := base64.StdEncoding.Strict().DecodeString(value)
	defer clear(der)
	if err != nil {
		return nil, invalid
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	key, _ := parsed.(*rsa.PrivateKey)
	if err != nil || key == nil || key.N == nil || key.N.BitLen() != livemodule.KeyBits ||
		key.E != livemodule.KeyExponent || key.Validate() != nil {
		return nil, invalid
	}
	return key, nil
}

func writePatch(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	err = errors.Join(writeErr, file.Close())
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}
