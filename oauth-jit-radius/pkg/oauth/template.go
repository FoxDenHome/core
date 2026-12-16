package oauth

import (
	"html/template"
	"log"
	"net/http"

	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/shared"
)

var templates = buildTemplates()

func buildTemplates() *template.Template {
	tpl, err := template.ParseFS(webHttpFs, "*.html")
	if err != nil {
		panic(err)
	}
	return tpl
}

type tplData struct {
	Data                interface{}
	Req                 *http.Request
	TimeHumanReadable   string
	TimeMachineReadable string
}

func RenderTemplate(wr http.ResponseWriter, r *http.Request, name string, data interface{}) {
	err := templates.ExecuteTemplate(wr, name, &tplData{
		Req:                 r,
		Data:                data,
		TimeHumanReadable:   shared.TimeHumanReadable,
		TimeMachineReadable: shared.TimeMachineReadable,
	})
	if err != nil {
		http.Error(wr, "Error rendering template", http.StatusInternalServerError)
		log.Printf("Error rendering template: %v", err)
		return
	}
}
