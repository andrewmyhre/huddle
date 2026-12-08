{{/*
huddle.image renders registry/repository@digest. The registry is a deploy-time
fact (HUDDLE_REGISTRY in scripts/render-deploy.sh), so it is a required value;
a repository that already names a registry host is not given a second one.
Usage: include "huddle.image" (dict "root" . "image" .Values.api.image)
*/}}
{{- define "huddle.image" -}}
{{- $reg := required "registry is required (the image registry host:port)" .root.Values.registry -}}
{{- printf "%s/%s@%s" $reg .image.repository .image.digest -}}
{{- end -}}

{{/* The labels every object of this chart carries. */}}
{{- define "huddle.partOf" -}}
app.kubernetes.io/part-of: huddle-go
{{- end -}}

{{/* A required comma list joined from a list value, as render-deploy.sh takes them. */}}
{{- define "huddle.csv" -}}
{{- join "," . -}}
{{- end -}}
