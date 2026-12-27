package desktop

import "path"

const (
	sessionViewerID = "interplanetaryinventoryviewer"
	// RJohnDev's Interplanetary Inventory Viewer 1.0.0 (Nexus mod 288).
	// Only an independently installed copy of this exact DLL is eligible.
	sessionViewerDigest = "e4335f5464a562aba194e8e1f1be664f7b56302208993c06c361538acb48420a"
)

func approvedViewer(id, digest string) bool {
	return id == sessionViewerID && digest == sessionViewerDigest
}

func approvedPersonalUI(id, digest string) bool {
	return approvedViewer(id, digest) || (id == "hudmetrics" && digest == sessionHudDigest)
}

func capturedPackRole(item packItem) string {
	if approvedViewer(item.ID, item.SHA256) {
		return "optional"
	}
	return "required"
}

// The reviewed Viewer is installed independently by each player and does
// not enter the offer, even if an older profile captured it as required.
func packItemRequiresTransfer(item packItem) bool {
	return item.Role == "required" && !approvedViewer(item.ID, item.SHA256)
}

func (a *App) profileAllowsViewer(root string) bool {
	library, _, err := loadPackLibrary(a.dir)
	if err != nil {
		return false
	}
	if active := library.Activations[root].Active; active != nil {
		for _, item := range active.Items {
			if item.ID == sessionViewerID {
				return packItemEnabled(item, true)
			}
		}
	}
	return true
}

func preparedSessionProof(digest string, ui []sessionFile) sessionPrepared {
	proof := sessionPrepared{RuntimeDigest: digest}
	for _, file := range ui {
		if proof.UI == nil {
			proof.UI = make(map[string]string, len(ui))
		}
		proof.UI[modpackID(path.Base(file.Path))] = file.SHA256
	}
	return proof
}
