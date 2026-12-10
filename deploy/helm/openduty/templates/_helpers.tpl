{{- define "openduty.image" -}}
{{- $ctx := index . 0 -}}{{- $name := index . 1 -}}
{{ $ctx.Values.image.registry }}/{{ $name }}:{{ default $ctx.Chart.AppVersion $ctx.Values.image.tag }}
{{- end -}}

{{- define "openduty.labels" -}}
app.kubernetes.io/name: openduty
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end -}}

{{- define "openduty.secretEnv" -}}
- name: {{ index . 0 }}
  valueFrom: { secretKeyRef: { name: {{ index . 2 }}, key: {{ index . 1 }}{{ if gt (len .) 3 }}, optional: true{{ end }} } }
{{- end -}}

{{- define "openduty.containerSecurity" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities: { drop: [ALL] }
{{- end -}}

{{/* Environment shared by core, timer and notify. */}}
{{- define "openduty.commonEnv" -}}
{{- $s := required "existingSecret is required" .Values.existingSecret -}}
- name: OPENDUTY_BASE_URL
  value: {{ .Values.baseURL | quote }}
{{ include "openduty.secretEnv" (list "OPENDUTY_DATABASE_URL" "database-url" $s) }}
{{ include "openduty.secretEnv" (list "OPENDUTY_CLAIM_DATABASE_URL" "claim-database-url" $s) }}
{{ include "openduty.secretEnv" (list "OPENDUTY_SIGNING_SECRET" "signing-secret" $s) }}
{{ include "openduty.secretEnv" (list "OPENDUTY_TWILIO_ACCOUNT_SID" "twilio-account-sid" $s true) }}
{{ include "openduty.secretEnv" (list "OPENDUTY_TWILIO_AUTH_TOKEN" "twilio-auth-token" $s true) }}
{{ include "openduty.secretEnv" (list "OPENDUTY_LLM_API_KEY" "llm-api-key" $s true) }}
{{- with .Values.extraEnv }}
{{ toYaml . }}
{{- end }}
{{- end -}}
