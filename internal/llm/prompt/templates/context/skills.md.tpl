{{- if .SkillsMetadata }}
{{.SkillsMetadata}}
{{- end }}
{{- range .ActiveSkills }}

## Active Skill Instructions
{{.}}
{{- end }}
