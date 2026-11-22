package stamps

import "embed"

// FS embeds all project onboarding stamp templates under deploy/stamps/.
//
//go:embed all:web all:android all:cpp
var FS embed.FS

// AvailableTemplates returns the supported project stamp template names in display order.
func AvailableTemplates() []string {
	return []string{"web", "android", "cpp"}
}
