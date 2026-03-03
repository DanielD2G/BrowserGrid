{{/*
Chart name, possibly overridden.
*/}}
{{- define "browsergrid.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Fully qualified release name.
*/}}
{{- define "browsergrid.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Chart label value.
*/}}
{{- define "browsergrid.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels applied to all resources.
*/}}
{{- define "browsergrid.labels" -}}
helm.sh/chart: {{ include "browsergrid.chart" . }}
{{ include "browsergrid.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels (shared across all components; add component label per-template).
*/}}
{{- define "browsergrid.selectorLabels" -}}
app.kubernetes.io/name: {{ include "browsergrid.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Compose a full image reference: registry/repository:tag
*/}}
{{- define "browsergrid.image" -}}
{{- if .registry }}
{{- printf "%s/%s:%s" .registry .repository .tag }}
{{- else }}
{{- printf "%s:%s" .repository .tag }}
{{- end }}
{{- end }}

{{/*
Secret name for API key authentication.
*/}}
{{- define "browsergrid.secretName" -}}
{{- if .Values.auth.existingSecret }}
{{- .Values.auth.existingSecret }}
{{- else }}
{{- include "browsergrid.fullname" . }}-api-key
{{- end }}
{{- end }}

{{/*
Internal URL for the fingerprint service.
*/}}
{{- define "browsergrid.fpserviceUrl" -}}
http://{{ include "browsergrid.fullname" . }}-fpservice.{{ .Release.Namespace }}.svc.cluster.local:8484
{{- end }}

{{/*
DNS name for the worker headless service (used by DNS discovery).
*/}}
{{- define "browsergrid.workerHeadlessDns" -}}
{{ include "browsergrid.fullname" . }}-worker-headless.{{ .Release.Namespace }}.svc.cluster.local
{{- end }}

{{/*
Internal URL for the orchestrator service.
*/}}
{{- define "browsergrid.orchestratorUrl" -}}
http://{{ include "browsergrid.fullname" . }}-orchestrator.{{ .Release.Namespace }}.svc.cluster.local:9090
{{- end }}
