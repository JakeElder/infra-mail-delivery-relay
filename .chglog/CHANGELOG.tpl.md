{{ range .Versions -}}
## {{ .Tag.Name }} ({{ .Tag.Date.Format "2006-01-02" }})

{{ range .CommitGroups -}}
### {{ .Title }}

{{ range .Commits -}}
- {{ .Subject }}
{{ end -}}
{{ end -}}

{{ end -}}
