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
{{- if .Values.webpush.existingSecret }}
{{- $sub := required "webpush.subject is required with webpush.existingSecret (mailto:you@example.com or an https URL)" .Values.webpush.subject }}
{{- range .Values.extraEnv }}
{{- if eq .name "OPENDUTY_WEBPUSH_KEY" }}{{ fail "set the Web Push key either with webpush.existingSecret or with OPENDUTY_WEBPUSH_KEY in extraEnv, not both" }}{{ end }}
{{- end }}
- name: OPENDUTY_WEBPUSH_KEY_FILE
  value: /etc/openduty/webpush/{{ .Values.webpush.secretKey }}
- name: OPENDUTY_WEBPUSH_SUBJECT
  value: {{ $sub | quote }}
{{- with .Values.webpush.extraHosts }}
- name: OPENDUTY_WEBPUSH_EXTRA_HOSTS
  value: {{ . | quote }}
{{- end }}
{{- end }}
{{- end -}}

{{/* The Web Push key file: a read-only Secret mount, same on every pod that uses the common environment. */}}
{{- define "openduty.webpushMounts" -}}
{{- if .Values.webpush.existingSecret }}
volumeMounts: [{ name: webpush-key, mountPath: /etc/openduty/webpush, readOnly: true }]
{{- end }}
{{- end -}}

{{- define "openduty.webpushVolumes" -}}
{{- if .Values.webpush.existingSecret }}
volumes:
  - name: webpush-key
    secret: { secretName: {{ .Values.webpush.existingSecret | quote }}, items: [{ key: {{ .Values.webpush.secretKey | quote }}, path: {{ .Values.webpush.secretKey | quote }} }], defaultMode: 0444 }
{{- end }}
{{- end -}}
