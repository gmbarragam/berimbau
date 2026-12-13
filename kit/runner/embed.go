// Package runner holds the Claude runner the binary writes into a project.
package runner

import _ "embed"

// Script is kit/runner/runner, the file `berimbau init` and `berimbau update` write as
// .berimbau/runners/claude.
//
//go:embed runner
var Script []byte
