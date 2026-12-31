{{- define "bot-approval.selector" -}}
app.kubernetes.io/name: bot-approval
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "bot-approval.secretEnv" -}}
valueFrom:
  secretKeyRef: {name: {{ .name | quote }}, key: {{ .key | quote }}}
{{- end -}}

{{- define "bot-approval.pods" -}}
- podSelector:
    matchLabels: {{- toYaml .podLabels | nindent 6 }}
{{- end -}}
