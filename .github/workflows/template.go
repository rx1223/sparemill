// Package workflows embeds the exact workflow also used by this repository.
package workflows

import _ "embed"

//go:embed smoke.yml
var Smoke string
