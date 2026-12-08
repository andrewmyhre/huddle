{{/* The labels every object carries. huddle-go/platform-version is what the
drift guard (IMM-3120) reads to tell which platform chart version is applied. */}}
{{- define "huddle-platform.labels" -}}
{ app.kubernetes.io/part-of: huddle-go, huddle-go/platform-version: {{ .Chart.Version | quote }} }
{{- end }}

{{/* The node addresses as quoted CEL list items: 'a', 'b'. Fails when the
list is empty, as the old deploy script did for an empty value. */}}
{{- define "huddle-platform.nodeCIDRsCEL" -}}
{{- $items := list -}}
{{- range (required "nodeCIDRs must list every node address as a /32" .Values.nodeCIDRs) -}}
{{- $items = append $items (printf "'%s'" .) -}}
{{- end -}}
{{- join ", " $items -}}
{{- end }}
