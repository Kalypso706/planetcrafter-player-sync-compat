package desktop

import "planetcrafter-player-sync/internal/assembly"

func managedLocalDLL(data []byte) bool {
	return assembly.HasManagedMetadata(data)
}
