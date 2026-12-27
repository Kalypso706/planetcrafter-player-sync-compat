package desktop

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestHostSyncRoundTrip(t *testing.T) {
	host, guest := temporaryRoot(t), temporaryRoot(t)
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	a := localArchiveTestDLL()
	b := append(localArchiveTestDLL(), 42)
	items := []packItem{{ID: "alpha", Role: "required", SHA256: syncDigest(a)}, {ID: "beta", Role: "required", SHA256: syncDigest(b)}, {ID: "other", Role: "host-only"}, {ID: "skip", Role: "optional"}}
	fileInF7Fixture(t, host, "plugins/Alpha.dll", string(a))
	fileInF7Fixture(t, host, "plugins/Beta.dll", string(b))
	fileInF7Fixture(t, guest, "plugins/Old/Beta.dll", "old")
	fileInF7Fixture(t, guest, "plugins/Extra.dll", "keep")
	p, err := syncPlan(guest.Name(), items)
	if err != nil || len(p.Changes) != 2 {
		t.Fatal(err, p)
	}
	if err = syncExport(host.Name(), items, dir, p.Bundle); err != nil {
		t.Fatal(err)
	}
	bad := p
	bad.Changes = append([]syncChange{}, p.Changes...)
	bad.Changes[0].Hash = syncDigest(b)
	if _, err = syncLoad(dir, bad); err == nil {
		t.Fatal("accepted wrong build")
	}
	data, err := syncLoad(dir, p)
	if err != nil {
		t.Fatal(err)
	}
	fail := errors.New("forced comparison failure")
	if err = syncInstall(guest.Name(), &p, data, func() error { return fail }); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	again, err := syncPlan(guest.Name(), items)
	if err != nil || again.Review != p.Review {
		t.Fatal("rollback failed", err)
	}
	if err = syncInstall(guest.Name(), &p, data, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	after, err := syncPlan(guest.Name(), items)
	if err != nil || len(after.Changes) != 0 {
		t.Fatal(err, after)
	}
	saved, err := os.ReadFile(filepath.Join(p.Backup, "beta.bak"))
	if err != nil || string(saved) != "old" {
		t.Fatal("backup", err)
	}
	extra, err := guest.ReadFile("plugins/Extra.dll")
	if err != nil || !bytes.Equal(extra, []byte("keep")) {
		t.Fatal("extra modified")
	}
	if err = syncInstall(guest.Name(), &p, data, func() error { return nil }); err == nil {
		t.Fatal("stale plan accepted")
	}
}
func TestHostSyncDuplicate(t *testing.T) {
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "plugins/A.dll", "one")
	fileInF7Fixture(t, root, "plugins/Other/A.dll", "two")
	if _, err := syncPlan(root.Name(), []packItem{{ID: "a", Role: "required", SHA256: syncDigest([]byte("one"))}}); err == nil {
		t.Fatal("duplicate accepted")
	}
}
