package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestHostR2AcceptsEquivalentWindowsDirectoryNames(t *testing.T) {
	fixture := setupHostR2Fixture(t)
	info, err := os.Lstat(fixture.profile)
	if err != nil {
		t.Fatal(err)
	}
	verify := func(t *testing.T, selected string) {
		t.Helper()
		profile, err := hostR2ReadProfile(t.Context(), selected, "r2modman")
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(info, profile.identity) {
			t.Fatal("profile verification changed the selected directory")
		}
	}
	t.Run("case", func(t *testing.T) {
		verify(t, strings.ToLower(fixture.profile))
	})
	t.Run("short path", func(t *testing.T) {
		value, err := syscall.UTF16PtrFromString(fixture.profile)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]uint16, 32768)
		n, err := syscall.GetShortPathName(value, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 || n >= uint32(len(buf)) {
			t.Skipf("Windows short path unavailable: %v", err)
		}
		short := syscall.UTF16ToString(buf[:n])
		long, _, err := hostR2CanonicalRoot(fixture.profile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.EqualFold(short, long) {
			t.Skip("Windows 8.3 aliases are unavailable on the temporary volume")
		}
		verify(t, filepath.Clean(short))
	})
}
