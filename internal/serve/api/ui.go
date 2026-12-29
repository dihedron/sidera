package api

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:generate go tool openapi-ui page generate --output ui openapi.yaml

//go:embed ui
var ui embed.FS

// UI is the page on which people read the API and try it, with a token of a
// program: static files, made from openapi.yaml by go generate. Who may see it
// is up to the caller.
func UI() http.Handler {
	files, err := fs.Sub(ui, "ui")
	if err != nil {
		panic(err) // the name above is wrong
	}
	return http.FileServerFS(files)
}
