package onboard

import "strings"

var androidMarkers = []string{
	"build.gradle",
	"build.gradle.kts",
	"settings.gradle",
	"settings.gradle.kts",
	"AndroidManifest.xml",
}

var cppMarkers = []string{
	"CMakeLists.txt",
}

var webMarkers = []string{
	"package.json",
}

// DetectTemplate infers the project stamp template ("android", "cpp", or "web")
// from repository root contents, falling back to fallbackTemplate (or "web" if empty).
func DetectTemplate(entries []ContentEntry, fallbackTemplate string) (tmpl string, detected bool, marker string) {
	byLower := make(map[string]string, len(entries))
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			continue
		}
		byLower[strings.ToLower(name)] = name
	}

	for _, m := range androidMarkers {
		if actual, ok := byLower[strings.ToLower(m)]; ok {
			return "android", true, actual
		}
	}
	for _, m := range cppMarkers {
		if actual, ok := byLower[strings.ToLower(m)]; ok {
			return "cpp", true, actual
		}
	}
	for _, m := range webMarkers {
		if actual, ok := byLower[strings.ToLower(m)]; ok {
			return "web", true, actual
		}
	}

	fb := strings.TrimSpace(fallbackTemplate)
	if fb == "" {
		fb = "web"
	}
	return fb, false, ""
}
