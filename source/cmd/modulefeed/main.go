// Command modulefeed signs reviewed live modules and their revocations.
package main

import (
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
)

const keyEnvironment = "PLAYER_SYNC_MODULE_SIGNING_KEY"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	in := flag.String("in", "", "canonical manifest draft to sign")
	dll := flag.String("module", "", "reviewed live module DLL")
	out := flag.String("out", "", "new signed manifest file or fixture directory")
	verify := flag.String("verify", "", "authenticate an unexpired signed manifest")
	public := flag.Bool("public-key", false, "print only the signing key's public parameters")
	fixtures := flag.Bool("fixtures", false, "sign positional DRAFT DLL pairs with a temporary synthetic key")
	flag.Parse()
	now := time.Now()
	if *fixtures && *in == "" && *dll == "" && *verify == "" && !*public && *out != "" {
		return writeFixtures(*out, flag.Args(), now)
	}
	if *fixtures || flag.NArg() != 0 {
		return usageError()
	}
	switch {
	case *public && *in == "" && *dll == "" && *out == "" && *verify == "":
		key, err := readKey()
		if err != nil {
			return err
		}
		params, err := publicParameters(&key.PublicKey)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(params)
	case !*public && *verify != "" && *in == "" && *out == "":
		return verifyManifest(*verify, *dll, now)
	case !*public && *verify == "" && *in != "" && *out != "":
		return signManifest(*in, *dll, *out, now)
	default:
		return usageError()
	}
}

func usageError() error {
	return errors.New("use modulefeed -in DRAFT [-module DLL] -out MANIFEST, -verify MANIFEST [-module DLL], -public-key, or -fixtures -out DIR DRAFT DLL ...")
}

func signManifest(draft, dll, out string, now time.Time) error {
	m, err := prepareManifest(draft, dll, now)
	if err != nil {
		return err
	}
	key, err := readKey()
	if err != nil {
		return err
	}
	signed, err := livemodule.Sign(m, now, key)
	if err != nil {
		return err
	}
	if _, err := livemodule.Verify(signed, now); err != nil {
		return errors.New("signing requires a build with the matching live module public key")
	}
	return writeNewFile(out, append(signed, '\n'))
}

func verifyManifest(name, dll string, now time.Time) error {
	data, err := readBounded(name, livemodule.MaxBytes)
	if err != nil {
		return err
	}
	m, err := livemodule.Verify(data, now)
	if err != nil {
		return err
	}
	if dll != "" {
		image, err := readDLL(dll)
		if err != nil {
			return err
		}
		if err := livemodule.VerifyDLL(m, image); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(os.Stdout, "%s revision %d %s\n", m.ID, m.Revision, livemodule.Digest(m))
	return err
}

func prepareManifest(draft, dll string, now time.Time) (livemodule.Module, error) {
	data, err := readBounded(draft, livemodule.MaxBytes)
	if err != nil {
		return livemodule.Module{}, err
	}
	var digest string
	if dll != "" {
		image, err := readDLL(dll)
		if err != nil {
			return livemodule.Module{}, err
		}
		sum := sha256.Sum256(image)
		digest = hex.EncodeToString(sum[:])
	}
	return livemodule.ParseDraft(data, digest, now)
}

func readDLL(path string) ([]byte, error) {
	if !strings.EqualFold(filepath.Ext(path), ".dll") {
		return nil, errors.New("live module must be a DLL file")
	}
	return readBounded(path, livemodule.MaxDLLBytes)
}

func readKey() (*rsa.PrivateKey, error) {
	invalid := errors.New("PLAYER_SYNC_MODULE_SIGNING_KEY requires a base64 PKCS#8 RSA-3072 key with exponent 65537")
	value := os.Getenv(keyEnvironment)
	os.Unsetenv(keyEnvironment)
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

type publicKeyParameters struct {
	DER string `json:"der"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func publicParameters(key *rsa.PublicKey) (publicKeyParameters, error) {
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		return publicKeyParameters{}, errors.New("could not encode the live module public key")
	}
	return publicKeyParameters{
		DER: base64.StdEncoding.EncodeToString(der),
		N:   base64.StdEncoding.EncodeToString(key.N.Bytes()),
		E:   base64.StdEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	}, nil
}

func readBounded(path string, limit int) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > int64(limit) {
		return nil, errors.New("input must be a regular file within its size limit")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("input changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > limit {
		return nil, errors.New("input exceeded its size limit or was empty")
	}
	return data, nil
}

func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}
