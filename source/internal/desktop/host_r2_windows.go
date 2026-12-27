package desktop

import (
	"context"
	"encoding/csv"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func hostR2CanonicalRoot(root string) (string, os.FileInfo, error) {
	// Verify every original component before asking Windows to expand its
	// aliases. A matching long name alone does not attest an ordinary path.
	original, err := openVortexAbsoluteDirectory(root)
	if err != nil {
		return "", nil, err
	}
	defer original.Close()
	value, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return "", nil, err
	}
	buf := make([]uint16, 32768)
	n, err := syscall.GetLongPathName(value, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || n >= uint32(len(buf)) {
		return "", nil, errors.New("Windows could not resolve the directory's long path.")
	}
	expanded := syscall.UTF16ToString(buf[:n])
	if !filepath.IsAbs(expanded) || filepath.Clean(expanded) != expanded ||
		!strings.EqualFold(filepath.VolumeName(root), filepath.VolumeName(expanded)) {
		return "", nil, errors.New("Windows returned an unsupported directory path.")
	}
	canonical, err := openVortexAbsoluteDirectory(expanded)
	if err != nil {
		return "", nil, err
	}
	defer canonical.Close()
	originalInfo, origErr := original.Stat(".")
	info, statErr := canonical.Stat(".")
	if origErr != nil || statErr != nil || !os.SameFile(originalInfo, info) {
		return "", nil, errors.New("The short and long paths refer to different directories.")
	}
	return expanded, info, nil
}

func hostR2ManagerRunning(ctx context.Context, manager string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	base := os.Getenv("SystemRoot")
	if !filepath.IsAbs(base) {
		return false, errors.New("SystemRoot is unavailable")
	}
	cmd := exec.CommandContext(ctx, filepath.Join(base, "System32", "tasklist.exe"), "/FO", "CSV", "/NH")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err != nil {
		return false, err
	}
	reader := csv.NewReader(strings.NewReader(string(out)))
	reader.FieldsPerRecord = 5
	rows, err := reader.ReadAll()
	if err != nil || len(rows) == 0 {
		return false, errors.New("could not read the Windows process list")
	}
	for _, row := range rows {
		if hostR2ManagerProcess(row[0], manager) {
			return true, nil
		}
	}
	return false, nil
}
