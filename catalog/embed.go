// Package catalog embeds hangar's built-in module catalog: module definitions
// with their value and manifest templates, and the profiles that group them.
// Everything here is data; see CONTRIBUTING.md to add a module.
package catalog

import "embed"

// FS holds modules/<name>/... and profiles/<name>.yaml.
//
//go:embed modules profiles
var FS embed.FS
