//go:build !linux && !windows

package desktop

import "os"

const steamPresenceReadFlags = os.O_RDONLY

func steamPresenceClient() (steamPresenceProcess, bool) {
	return steamPresenceProcess{}, false
}
