package web

import (
	"embed"
	"html/template"
	"net/http"
)

//go:embed index.html
var indexHTML embed.FS

type Config struct {
	Token string
}

func Handler(cfg Config) http.Handler {
	tmpl := template.Must(template.ParseFS(indexHTML, "index.html"))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/ui" && r.URL.Path != "/ui/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := tmpl.Execute(w, cfg); err != nil {
			http.Error(w, "internal server error", http.StatusInternalServerError)
		}
	})
}
