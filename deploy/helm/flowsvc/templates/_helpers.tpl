{{- define "flowsvc.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 40 | trimSuffix "-" -}}
{{- end -}}

{{- /* Short enough that every name built from it is a valid label. */ -}}
{{- define "flowsvc.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 40 | trimSuffix "-" -}}
{{- else if contains (include "flowsvc.name" .) .Release.Name -}}
{{- .Release.Name | trunc 40 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name (include "flowsvc.name" .) | trunc 40 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "flowsvc.selectorLabels" -}}
app.kubernetes.io/name: {{ include "flowsvc.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "flowsvc.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{ include "flowsvc.selectorLabels" . }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- /* An image: (list $ "flow-api"). */ -}}
{{- define "flowsvc.image" -}}
{{- $root := index . 0 -}}
image: {{ printf "%s/%s:%s" $root.Values.image.registry (index . 1) ($root.Values.image.tag | default $root.Chart.AppVersion) | quote }}
imagePullPolicy: {{ $root.Values.image.pullPolicy }}
{{- end -}}

{{- /* The pod settings every workload shares. */ -}}
{{- define "flowsvc.podCommon" -}}
automountServiceAccountToken: false
{{- with .Values.imagePullSecrets }}
imagePullSecrets: {{- toYaml . | nindent 2 }}
{{- end }}
securityContext:
  runAsNonRoot: true
  runAsUser: 65532
  runAsGroup: 65532
  # Makes mounted Secrets and the state volume the daemons' own.
  fsGroup: 65532
  seccompProfile:
    type: RuntimeDefault
{{- end -}}

{{- define "flowsvc.containerSecurity" -}}
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  capabilities:
    drop: ["ALL"]
{{- end -}}

{{- /* Where a component's pods may run: its values. */ -}}
{{- define "flowsvc.scheduling" -}}
{{- with .nodeSelector }}
nodeSelector: {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .tolerations }}
tolerations: {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .affinity }}
affinity: {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{- /*
Liveness asks only whether the process serves: restarting it brings neither
NATS nor ClickHouse back. Call with the path readiness asks.
*/ -}}
{{- define "flowsvc.probes" -}}
livenessProbe:
  httpGet: {path: /healthz, port: metrics}
  initialDelaySeconds: 10
  periodSeconds: 30
readinessProbe:
  httpGet: {path: {{ . }}, port: metrics}
  periodSeconds: 10
{{- end -}}

{{- /* The ClickHouse DSN of a login: (list $ "writer"). */ -}}
{{- define "flowsvc.clickhouseDSN" -}}
{{- $ch := (index . 0).Values.clickhouse -}}
{{- $user := index $ch.users (index . 1) | default "" -}}
{{- if not (regexMatch "^[A-Za-z0-9_.-]+$" $user) -}}
{{- fail (printf "clickhouse.users.%s is %q: use letters, digits, _, . and -" (index . 1) $user) -}}
{{- end -}}
{{- $host := required "clickhouse.host is required: this chart does not deploy ClickHouse" $ch.host -}}
{{- if contains ":" $host }}{{ $host = printf "[%s]" $host }}{{ end -}}
clickhouse://{{ $user }}@{{ $host }}:{{ $ch.port | int }}/flows
{{- if $ch.secure }}?secure=true{{ if $ch.caSecret }}&ca_file=/etc/clickhouse-ca/ca.crt{{ end }}
{{- else if $ch.caSecret }}{{ fail "clickhouse.caSecret is set and clickhouse.secure is false, which would connect without TLS" }}
{{- end -}}
{{- end -}}

{{- define "flowsvc.clickhouseSecret" -}}
{{- .Values.clickhouse.existingSecret | default (printf "%s-clickhouse" (include "flowsvc.fullname" .)) -}}
{{- end -}}

{{- /* The mounts and volumes of the logins a pod uses: (list $ "api" "ref"). */ -}}
{{- define "flowsvc.clickhouseMounts" -}}
- name: clickhouse
  mountPath: /etc/clickhouse
  readOnly: true
{{- if (index . 0).Values.clickhouse.caSecret }}
- name: clickhouse-ca
  mountPath: /etc/clickhouse-ca
  readOnly: true
{{- end }}
{{- end -}}

{{- define "flowsvc.clickhouseVolumes" -}}
{{- $root := index . 0 -}}
- name: clickhouse
  secret:
    secretName: {{ include "flowsvc.clickhouseSecret" $root }}
    defaultMode: 0440
    items:
      {{- range rest . }}
      - {key: {{ . }}, path: {{ . }}}
      {{- end }}
{{- with $root.Values.clickhouse.caSecret }}
- name: clickhouse-ca
  secret:
    secretName: {{ . }}
    items: [{key: ca.crt, path: ca.crt}]
{{- end }}
{{- end -}}

{{- define "flowsvc.natsURL" -}}
{{- required "nats.url is required: this chart does not deploy NATS" .Values.nats.url -}}
{{- end -}}

{{- define "flowsvc.natsMounts" -}}
{{- if .Values.nats.tls.enabled }}
- name: nats-tls
  mountPath: /etc/nats-tls
  readOnly: true
{{- end }}
{{- end -}}

{{- /* A client's certificate: (list $ "writer"). */ -}}
{{- define "flowsvc.natsVolumes" -}}
{{- $tls := (index . 0).Values.nats.tls -}}
{{- if $tls.enabled }}
- name: nats-tls
  secret:
    secretName: {{ required (printf "nats.tls.secrets.%s is required: a Secret with ca.crt, tls.crt and tls.key. To run NATS without TLS, where anything that can reach it can write flows, set nats.tls.enabled=false" (index . 1)) (index $tls.secrets (index . 1)) }}
    defaultMode: 0440
{{- end }}
{{- end -}}

{{- /*
A daemon's configuration file: the chart's settings, under the ones every
daemon has, under the component's config. (list $ $component $settings)
*/ -}}
{{- define "flowsvc.config" -}}
{{- $root := index . 0 -}}
{{- $c := dict "log_level" $root.Values.logLevel "log_format" $root.Values.logFormat -}}
{{- toYaml (mergeOverwrite $c (index . 2) (deepCopy (index . 1).config)) -}}
{{- end -}}

{{- /* nats_url and nats_tls, as a dict in JSON. */ -}}
{{- define "flowsvc.natsConfig" -}}
{{- $c := dict "nats_url" (include "flowsvc.natsURL" .) -}}
{{- if .Values.nats.tls.enabled -}}
{{- $_ := set $c "nats_tls" (dict "ca_file" "/etc/nats-tls/ca.crt" "cert_file" "/etc/nats-tls/tls.crt" "key_file" "/etc/nats-tls/tls.key") -}}
{{- end -}}
{{- toJson $c -}}
{{- end -}}
