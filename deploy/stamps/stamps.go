package stamps

import "embed"

// FS embeds all project onboarding stamp templates under deploy/stamps/.
//
//go:embed all:web
var FS embed.FS
