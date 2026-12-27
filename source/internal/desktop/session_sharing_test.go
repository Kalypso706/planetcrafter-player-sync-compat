package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionSharingPolicyDefaults(t *testing.T) {
	for _, test := range []struct {
		name, file     string
		enforce, share bool
	}{
		{"empty", "", true, true},
		{"missing keys", "# Only the strict option was set\n[Multiplayer]\nStrictModParity = false\n", true, true},
		{"saved opt-outs", "\ufeff[ Multiplayer ]\r\nEnforceModCompatibility = FALSE\r\nShareManifestWithHost = false\r\n", false, false},
		{"saved share opt-out", "[multiplayer]\n SHAREMANIFESTWITHHOST = False\n", true, false},
		{"saved host opt-out", "[Multiplayer]\nEnforceModCompatibility = false\n", false, true},
		{"valid rules", "[Multiplayer mod rules]\nRules = mod.a:Required:1.0.0;mod.b:HostOnly;mod.c:Exact\n", true, true},
		{"longest allowed minimum", "[Multiplayer mod rules]\nRules = mod.a:Required:2147483647.2147483647.2147483647.2147483647\n", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := temporaryRoot(t)
			fileInF7Fixture(t, root, guestPolicyName, test.file)
			policy, err := readSessionSharingPolicy(t.Context(), root.Name())
			if err != nil || policy.enforce != test.enforce || policy.share != test.share {
				t.Fatalf("policy = %+v, want enforce=%v share=%v: %v", policy, test.enforce, test.share, err)
			}
		})
	}
	for _, configExists := range []bool{false, true} {
		root := temporaryRoot(t)
		if configExists {
			if err := root.Mkdir("config", 0700); err != nil {
				t.Fatal(err)
			}
		}
		policy, err := readSessionSharingPolicy(t.Context(), root.Name())
		if err != nil || !policy.enforce || !policy.share {
			t.Fatalf("missing policy did not use the bridge's enabled defaults: %+v, %v", policy, err)
		}
	}
}

func TestSessionSharingPolicyRejectsInvalidOrRedirectedFiles(t *testing.T) {
	for _, test := range []struct{ name, file string }{
		{"duplicate selection", "[Multiplayer]\nShareManifestWithHost=false\nsharemanifestwithhost=true\n"},
		{"invalid value", "[Multiplayer]\nEnforceModCompatibility=maybe\n"},
		{"malformed setting", "[Multiplayer]\nShareManifestWithHost false\n"},
		{"malformed section", "[Multiplayer\nShareManifestWithHost=false\n"},
		{"malformed minimum", "[Multiplayer mod rules]\nRules=mod.a:Required:01.2\n"},
		{"minimum overflow", "[Multiplayer mod rules]\nRules=mod.a:Required:2147483648.1\n"},
		{"minimum with too many components", "[Multiplayer mod rules]\nRules=mod.a:Required:1.2.3.4.5\n"},
		{"invalid strict value", "[Multiplayer]\nStrictModParity=unknown\n"},
		{"duplicate rule", "[Multiplayer mod rules]\nRules=mod.a:Exact;MOD.A:Prohibited\n"},
		{"invalid UTF-8", "[Multiplayer]\nShareManifestWithHost=\xff\n"},
		{"embedded NUL", "[Multiplayer]\nShareManifestWithHost=false\x00\n"},
		{"embedded carriage return", "[Multiplayer]\nShareManifestWithHost = false\rEnforceModCompatibility=false\n"},
		{"oversized", strings.Repeat(" ", sessionConfigLimit+1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := temporaryRoot(t)
			fileInF7Fixture(t, root, guestPolicyName, test.file)
			policy, err := readSessionSharingPolicy(t.Context(), root.Name())
			if err == nil || policy.share || policy.enforce {
				t.Fatalf("invalid policy produced enabled selections: %+v, %v", policy, err)
			}
		})
	}
	t.Run("configuration path is a file", func(t *testing.T) {
		root := temporaryRoot(t)
		fileInF7Fixture(t, root, "config", "ordinary file in place of the config directory")
		if _, err := readSessionSharingPolicy(t.Context(), root.Name()); err == nil {
			t.Fatal("non-directory config path treated as an absent policy")
		}
	})
	t.Run("redirected directory", func(t *testing.T) {
		root := temporaryRoot(t)
		target := t.TempDir()
		if err := os.Symlink(target, filepath.Join(root.Name(), "config")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := readSessionSharingPolicy(t.Context(), root.Name()); err == nil {
			t.Fatal("redirected directory treated as an absent policy")
		}
	})
	t.Run("redirected file", func(t *testing.T) {
		root := temporaryRoot(t)
		target := temporaryRoot(t)
		fileInF7Fixture(t, target, guestPolicyName, "[Multiplayer]\nShareManifestWithHost=false\n")
		if err := root.Mkdir("config", 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(target.Name(), guestPolicyName), filepath.Join(root.Name(), guestPolicyName)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := readSessionSharingPolicy(t.Context(), root.Name()); err == nil {
			t.Fatal("redirected file treated as an absent policy")
		}
	})
}
