package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWindowsGameSnapshot(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := strings.ToUpper(filepath.Base(exe))
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if found, err := windowsProcessRunning(ctx, name); err != nil || !found {
		t.Fatalf("current process: found=%t err=%v", found, err)
	}
	if found, err := windowsProcessRunning(ctx, name+"*"); err != nil || found {
		t.Fatalf("non-exact match: found=%t err=%v", found, err)
	}
	start := time.Now()
	running, err := gameRunning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("game running=%t scan=%s", running, time.Since(start))
	cancel()
	if found, err := gameRunning(ctx); found || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled snapshot: found=%t err=%v", found, err)
	}
}
