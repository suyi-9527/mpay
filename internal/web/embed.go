package web

import (
	"embed"
	"html/template"
)

//go:embed templates/*.html
var fs embed.FS

// MustTemplates 解析并返回嵌入的全部前端 HTML 模板（包含 cashier.html、message.html、admin.html）。
func MustTemplates() *template.Template {
	return template.Must(template.ParseFS(fs, "templates/*.html"))
}
