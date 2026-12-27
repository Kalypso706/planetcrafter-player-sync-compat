package desktop

import (
	"io/fs"
	"strings"
)

func vortexLocalVolume(path string) bool {
	return strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//")
}

func vortexFileSymlink(info fs.FileInfo) bool {
	return info.Mode()&fs.ModeSymlink != 0
}
