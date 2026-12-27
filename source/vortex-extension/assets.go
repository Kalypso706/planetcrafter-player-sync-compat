// Package vortexextension exposes the same connector files Vortex imports.
package vortexextension

import _ "embed"

//go:embed index.js
var script string

//go:embed info.json
var manifest string

func Files() (indexJS, infoJSON string) {
	return script, manifest
}
