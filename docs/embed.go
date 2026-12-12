// Package docs holds the documents the binary prints.
package docs

import _ "embed"

// AgentSetup is docs/agent-setup.md, the guide `berimbau help setup` prints.
//
//go:embed agent-setup.md
var AgentSetup string
