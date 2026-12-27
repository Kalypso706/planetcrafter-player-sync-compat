package desktop

import (
	"bytes"
	"context"
	"debug/pe"
	"os"
	"strings"
	"testing"
	"time"
)

// Run with PLAYER_SYNC_TEST_BEPINEX_RELEASE=1 to verify the current upstream
// package without deploying it or loading any binaries from it.
func TestDependencyLiveBepInExRelease(t *testing.T) {
	if os.Getenv("PLAYER_SYNC_TEST_BEPINEX_RELEASE") != "1" {
		t.Skip("set PLAYER_SYNC_TEST_BEPINEX_RELEASE=1 to verify the official BepInEx package")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	sources := dependencySources{}
	release, err := sources.Resolve(ctx, dependencyBepInEx)
	if err != nil {
		t.Fatalf("resolve current BepInEx release: %v", err)
	}
	archive, err := sources.Download(ctx, release)
	if err != nil {
		t.Fatalf("verify BepInEx %s download: %v", release.Version, err)
	}
	files, err := unpackProvisionRelease(release, archive)
	if err != nil {
		t.Fatalf("inspect BepInEx %s package: %v", release.Version, err)
	}
	for _, required := range []string{
		"winhttp.dll",
		"doorstop_config.ini",
		".doorstop_version",
		"BepInEx/core/BepInEx.dll",
		"BepInEx/core/BepInEx.Preloader.dll",
	} {
		if len(files[required]) == 0 {
			t.Fatalf("BepInEx %s missing deployment file %s", release.Version, required)
		}
	}
	doorstop, err := pe.NewFile(bytes.NewReader(files["winhttp.dll"]))
	if err != nil {
		t.Fatalf("Doorstop loader is not a Windows PE file: %v", err)
	}
	defer doorstop.Close()
	if _, x64 := doorstop.OptionalHeader.(*pe.OptionalHeader64); !x64 ||
		doorstop.Machine != pe.IMAGE_FILE_MACHINE_AMD64 ||
		doorstop.Characteristics&pe.IMAGE_FILE_DLL == 0 {
		t.Fatal("Doorstop loader is not a Windows x64 DLL")
	}
	version := strings.TrimSpace(string(files[".doorstop_version"]))
	if _, valid := dependencyVersion(version); !valid {
		t.Fatal("Doorstop version is missing or malformed")
	}
	settings := string(files["doorstop_config.ini"])
	if !doorstopGeneralConfigured(settings) {
		t.Fatal("Doorstop launcher configuration failed Player Sync launch preflight")
	}
	inGeneral := false
	var enabled, target string
	for _, line := range strings.Split(settings, "\n") {
		line = strings.TrimSpace(strings.ToLower(line))
		if strings.HasPrefix(line, "[") {
			inGeneral = line == "[general]"
		}
		if !inGeneral {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "enabled":
			enabled = strings.TrimSpace(value)
		case "target_assembly":
			target = strings.ReplaceAll(strings.Trim(strings.TrimSpace(value), `"`), `\`, "/")
		}
	}
	if enabled != "true" || target != "bepinex/core/bepinex.preloader.dll" {
		t.Fatal("Doorstop does not enable the staged BepInEx preloader")
	}
	t.Logf("verified BepInEx %s archive and %d deployment files with Doorstop %s", release.Version, len(files), version)
}
