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

{{/* The platform cap: the storage classes a sessions, repository workspace or
extra volume claim may use, as quoted CEL list items: 'longhorn'. Every class must be a DNS subdomain name, so a value cannot
break out of the CEL string. */}}
{{- define "huddle-platform.admittedStorageClassesCEL" -}}
{{- $items := list -}}
{{- range (required "admittedStorageClasses must list at least one storage class" .Values.admittedStorageClasses) -}}
{{- if not (regexMatch "^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$" .) -}}
{{- fail (printf "admittedStorageClasses: %q is not a storage class name" .) -}}
{{- end -}}
{{- $items = append $items (printf "'%s'" .) -}}
{{- end -}}
{{- join ", " $items -}}
{{- end }}
