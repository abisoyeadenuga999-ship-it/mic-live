package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// withSecurityHeaders enforces zero external referrer leakage, CSP, HSTS (on HTTPS), and MIME/frame hardening (SEC-8).
func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		w.Header().Set(
			"Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'",
		)
		if isHTTPSRequest(r) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// registerStaticSPA serves the compiled React SPA from STATIC_DIR (default /app/web)
// when present in single-container self-hosted builds, while keeping unknown /api/* paths JSON 404.
func (s *Server) registerStaticSPA() {
	staticDir := strings.TrimSpace(os.Getenv("STATIC_DIR"))
	if staticDir == "" {
		staticDir = "/app/web"
	}
	indexPath := filepath.Join(staticDir, "index.html")
	info, err := os.Stat(indexPath)
	if err != nil || info.IsDir() {
		return
	}

	absRoot, err := filepath.Abs(staticDir)
	if err != nil {
		return
	}
	fileServer := http.FileServer(http.Dir(absRoot))

	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "Requested endpoint was not found")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, http.StatusMethodNotAllowed, "Method not allowed")
			return
		}

		rel := strings.TrimPrefix(filepath.Clean(r.URL.Path), "/")
		if rel != "" && rel != "." {
			candidate := filepath.Join(absRoot, rel)
			if strings.HasPrefix(candidate, absRoot+string(filepath.Separator)) {
				if st, statErr := os.Stat(candidate); statErr == nil && !st.IsDir() {
					if strings.HasPrefix(rel, "assets/") || strings.HasPrefix(rel, "fonts/") {
						w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
					}
					fileServer.ServeHTTP(w, r)
					return
				}
			}
		}

		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, r, filepath.Join(absRoot, "index.html"))
	})
}
