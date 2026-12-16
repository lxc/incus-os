package rest

import (
	"net/http"

	"github.com/lxc/incus-os/incus-osd/internal/rest/response"
)

// documentationPath is where the image ships the rendered documentation.
const documentationPath = "/usr/share/incus-os/doc"

// apiDocumentation serves the rendered IncusOS documentation.
func (*Server) apiDocumentation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Content-Type", "application/json")

		_ = response.NotImplemented(nil).Render(w)

		return
	}

	// Redirect to the directory, relative so it also works behind a proxy prefix.
	if r.URL.Path == "/documentation" {
		w.Header().Set("Location", "documentation/")
		w.WriteHeader(http.StatusMovedPermanently)

		return
	}

	http.StripPrefix("/documentation", http.FileServer(http.Dir(documentationPath))).ServeHTTP(w, r)
}
