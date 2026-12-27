package desktop

import (
	"embed"
	"net/http"
)

//go:embed web/lean/index.html web/lean/app.js web/lean/style.css web/lean/preflight.js web/lean/presence.js web/lean/mod-manager.js web/lean/mod-manager.css web/lean/repairs.js web/lean/repairs.css web/lean/signed-repairs.js web/lean/live-modules.js web/lean/live-modules.css web/lean/profile-vault.js web/lean/profile-vault.css web/lean/suggestions.js web/guest-session.js web/guest-session.css
//go:embed web/lean/guest-history.js
var assets embed.FS

func (a *App) registerDesktopRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/game-session", a.gameSession)
	mux.HandleFunc("POST /api/game-error", a.gameError)
	mux.HandleFunc("GET /api/assistant", a.getAssistant)
	mux.HandleFunc("POST /api/assistant", a.postAssistant)
	mux.HandleFunc("POST /api/assistant/bridge", a.bridgeAssistant)
	mux.HandleFunc("POST /api/workflow-reports", a.setWorkflowReports)
	mux.HandleFunc("GET /api/live-repairs", a.getLiveRepairs)
	mux.HandleFunc("POST /api/live-repairs/operation", a.liveRepairOperation)
	mux.HandleFunc("GET /api/live-recipes", a.getLiveRecipes)
	mux.HandleFunc("POST /api/live-recipes/import", a.importLiveRecipe)
	mux.HandleFunc("POST /api/live-recipes/operation", a.postLiveRecipeOperation)
	mux.HandleFunc("GET /api/live-modules", a.getLiveModules)
	mux.HandleFunc("POST /api/live-modules/import", a.importLiveModule)
	mux.HandleFunc("POST /api/live-modules/operation", a.postLiveModuleOperation)
	mux.HandleFunc("GET /api/profile-vault", a.getProfileVault)
	mux.HandleFunc("POST /api/profile-vault", a.postProfileVault)
	mux.HandleFunc("GET /api/game-repairs/session", a.gameRepairSession)
	mux.HandleFunc("POST /api/game-repairs/poll", a.gameRepairPoll)
	mux.HandleFunc("GET /api/repair-peer", a.repairPeerStatus)
	mux.HandleFunc("POST /api/remote-support-shortcut", a.changeRemoteSupportShortcut)
	mux.HandleFunc("POST /api/repair-peer", a.repairPeerAction(officialRepairPeerTransport()))
	mux.HandleFunc("GET /api/suggestions", a.getSuggestions)
	mux.HandleFunc("POST /api/suggestions", a.postSuggestions)
	mux.HandleFunc("POST /api/suggestions/install", a.installSuggestedViewer)
	mux.HandleFunc("POST /api/guest-packages", a.postGuestPackages)
	mux.HandleFunc("POST /api/guest-packages/zip", a.postGuestPackageZIP)
	for pattern, name := range map[string]string{
		"GET /{$}":               "web/lean/index.html",
		"GET /app.js":            "web/lean/app.js",
		"GET /preflight.js":      "web/lean/preflight.js",
		"GET /presence.js":       "web/lean/presence.js",
		"GET /style.css":         "web/lean/style.css",
		"GET /mod-manager.js":    "web/lean/mod-manager.js",
		"GET /mod-manager.css":   "web/lean/mod-manager.css",
		"GET /repairs.js":        "web/lean/repairs.js",
		"GET /signed-repairs.js": "web/lean/signed-repairs.js",
		"GET /live-modules.js":   "web/lean/live-modules.js",
		"GET /live-modules.css":  "web/lean/live-modules.css",
		"GET /profile-vault.js":  "web/lean/profile-vault.js",
		"GET /profile-vault.css": "web/lean/profile-vault.css",
		"GET /repairs.css":       "web/lean/repairs.css",
		"GET /suggestions.js":    "web/lean/suggestions.js",
		"GET /guest-session.js":  "web/guest-session.js",
		"GET /guest-session.css": "web/guest-session.css",
		"GET /guest-history.js":  "web/lean/guest-history.js",
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, assets, name)
		})
	}
}
