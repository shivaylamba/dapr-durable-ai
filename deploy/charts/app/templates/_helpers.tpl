{{- define "app.name" -}}
{{- required "name is required" .Values.name -}}
{{- end -}}

{{- define "app.labels" -}}
app.kubernetes.io/name: {{ include "app.name" . }}
app.kubernetes.io/part-of: durable-ai
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/version: {{ include "app.imageTag" . | quote }}
{{- end -}}

{{- define "app.selector" -}}
app.kubernetes.io/name: {{ include "app.name" . }}
{{- end -}}

{{- define "app.daprAnnotations" -}}
{{- if .Values.dapr.enabled }}
dapr.io/enabled: "true"
dapr.io/app-id: {{ include "app.name" . | quote }}
dapr.io/app-port: {{ .Values.port | quote }}
dapr.io/app-protocol: {{ .Values.dapr.appProtocol | quote }}
dapr.io/config: {{ .Values.dapr.config | default (printf "%s-config" (include "app.name" .)) | quote }}
dapr.io/log-as-json: "true"
dapr.io/log-level: {{ .Values.dapr.logLevel | quote }}
dapr.io/enable-metrics: "true"
dapr.io/metrics-port: "9090"
dapr.io/sidecar-cpu-request: {{ .Values.dapr.sidecar.cpuRequest | quote }}
dapr.io/sidecar-cpu-limit: {{ .Values.dapr.sidecar.cpuLimit | quote }}
dapr.io/sidecar-memory-request: {{ .Values.dapr.sidecar.memoryRequest | quote }}
dapr.io/sidecar-memory-limit: {{ .Values.dapr.sidecar.memoryLimit | quote }}
# The sidecar is a Go process: tell its garbage collector about the limit so it
# collects before the kernel kills it.
dapr.io/env: "GOMEMLIMIT={{ include "app.gomemlimit" .Values.dapr.sidecar.memoryLimit }}"
dapr.io/graceful-shutdown-seconds: {{ sub (int .Values.terminationGracePeriodSeconds) (int .Values.preStopSeconds) | max 5 | quote }}
dapr.io/sidecar-seccomp-profile-type: RuntimeDefault
{{- with .Values.dapr.maxBodySize }}
dapr.io/max-body-size: {{ . | quote }}
{{- end }}
{{- with .Values.dapr.apiTokenSecret }}
dapr.io/api-token-secret: {{ . | quote }}
{{- end }}
{{- with .Values.dapr.appTokenSecret }}
dapr.io/app-token-secret: {{ . | quote }}
{{- end }}
{{- end }}
{{- end -}}

{{/* 90% of a Mi memory limit, as a Go GOMEMLIMIT value. */}}
{{- define "app.gomemlimit" -}}
{{- $mi := . | toString | trimSuffix "Mi" | int -}}
{{- printf "%dMiB" (div (mul $mi 9) 10) -}}
{{- end -}}

{{- define "app.podTemplate" -}}
metadata:
  labels:
    {{- include "app.labels" . | nindent 4 }}
    {{- with .Values.podLabels }}{{ toYaml . | nindent 4 }}{{ end }}
  annotations:
    {{- if .Values.configFiles }}
    checksum/config-files: {{ toJson .Values.configFiles | sha256sum }}
    {{- end }}
    {{- include "app.daprAnnotations" . | nindent 4 }}
    {{- with .Values.podAnnotations }}{{ toYaml . | nindent 4 }}{{ end }}
spec:
  serviceAccountName: {{ include "app.name" . }}
  terminationGracePeriodSeconds: {{ .Values.terminationGracePeriodSeconds }}
  securityContext:
    runAsNonRoot: true
    runAsUser: {{ .Values.runAsUser }}
    runAsGroup: {{ .Values.runAsUser }}
    fsGroup: {{ .Values.runAsUser }}
    seccompProfile: {type: RuntimeDefault}
  {{- with .Values.nodeSelector }}
  nodeSelector: {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with .Values.tolerations }}
  tolerations: {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- if .Values.topologySpread.enabled }}
  topologySpreadConstraints:
    {{- if ne .Values.topologySpread.zoneKey "kubernetes.io/hostname" }}
    - maxSkew: 1
      topologyKey: {{ .Values.topologySpread.zoneKey }}
      whenUnsatisfiable: ScheduleAnyway
      labelSelector:
        matchLabels: {{- include "app.selector" . | nindent 10 }}
    {{- end }}
    - maxSkew: 1
      topologyKey: kubernetes.io/hostname
      whenUnsatisfiable: ScheduleAnyway
      labelSelector:
        matchLabels: {{- include "app.selector" . | nindent 10 }}
  {{- end }}
  containers:
    - name: app
      image: "{{ required "image.repository is required" .Values.image.repository }}:{{ include "app.imageTag" . }}"
      imagePullPolicy: {{ .Values.image.pullPolicy }}
      ports:
        - name: http
          containerPort: {{ .Values.port }}
      env:
        - name: PORT
          value: {{ .Values.port | quote }}
        {{- range $k, $v := .Values.env }}
        {{- if not (kindIs "invalid" $v) }}{{/* a null value unsets a shared variable for one service */}}
        - name: {{ $k }}
          value: {{ $v | quote }}
        {{- end }}
        {{- end }}
        {{- range $k, $v := .Values.secretEnv }}
        - name: {{ $k }}
          valueFrom: {secretKeyRef: {name: {{ $v.secret }}, key: {{ $v.key }}}}
        {{- end }}
        {{- if .Values.dapr.enabled }}
        {{- with .Values.dapr.appTokenSecret }}
        - name: APP_API_TOKEN
          valueFrom: {secretKeyRef: {name: {{ . }}, key: token}}
        {{- end }}
        {{- with .Values.dapr.apiTokenSecret }}
        - name: DAPR_API_TOKEN
          valueFrom: {secretKeyRef: {name: {{ . }}, key: token}}
        {{- end }}
        {{- end }}
      startupProbe:
        httpGet: {path: {{ .Values.probes.livenessPath }}, port: http}
        periodSeconds: 2
        failureThreshold: 60
      livenessProbe:
        httpGet: {path: {{ .Values.probes.livenessPath }}, port: http}
        periodSeconds: 10
        failureThreshold: 3
      readinessProbe:
        httpGet: {path: {{ .Values.probes.readinessPath }}, port: http}
        periodSeconds: 5
        failureThreshold: 3
      lifecycle:
        preStop:
          sleep: {seconds: {{ .Values.preStopSeconds }}}
      resources:
        {{- toYaml .Values.resources | nindent 8 }}
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: {drop: ["ALL"]}
      volumeMounts:
        - {name: tmp, mountPath: /tmp}
        {{- range $path, $_ := .Values.configFiles }}
        - name: config-files
          mountPath: {{ $path }}
          subPath: {{ $path | sha256sum | trunc 16 }}
          readOnly: true
        {{- end }}
  volumes:
    - name: tmp
      emptyDir: {sizeLimit: 256Mi}
    {{- if .Values.configFiles }}
    - name: config-files
      configMap:
        name: {{ include "app.name" . }}-files
    {{- end }}
{{- end -}}


{{/*
The image tag: image.tag when set, otherwise this service's entry in the
environment's images file (deploy/envs/<env>/images.yaml), which the release
workflow updates and which has the shape `<service>: {tag: "<tag>"}`.
*/}}
{{- define "app.imageTag" -}}
{{- $own := index .Values (include "app.name" .) | default dict -}}
{{- required "an image tag is required: set image.tag or <service>.tag" (.Values.image.tag | default (get $own "tag")) -}}
{{- end -}}
