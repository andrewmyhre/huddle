{{/* The labels every object carries. huddle-go/platform-version is what the
drift guard (IMM-3120) reads to tell which platform chart version is applied. */}}
{{- define "huddle-platform.labels" -}}
{ app.kubernetes.io/part-of: huddle-go, huddle-go/platform-version: {{ .Chart.Version | quote }} }
{{- end }}

{{/* The node addresses as quoted CEL list items: 'a', 'b'. Fails when the
list is empty. */}}
{{- define "huddle-platform.nodeCIDRsCEL" -}}
{{- $items := list -}}
{{- range (required "nodeCIDRs must list every node address as a /32" .Values.nodeCIDRs) -}}
{{- $items = append $items (printf "'%s'" .) -}}
{{- end -}}
{{- join ", " $items -}}
{{- end }}

{{/* IMM-3126: every ValidatingAdmissionPolicy and Binding syncs in Argo wave -1,
before the default wave 0 that holds every Role, RoleBinding and ClusterRole.
On a first install a policy that bounds a ServiceAccount's grant must exist
before the grant does. Plain Helm installs a policy AFTER the RBAC; that gap
is harmless while nothing runs as the API's ServiceAccount (docs/install.md,
"Install order"). */}}
{{- define "huddle-platform.policyWave" -}}
{ argocd.argoproj.io/sync-wave: "-1" }
{{- end }}
