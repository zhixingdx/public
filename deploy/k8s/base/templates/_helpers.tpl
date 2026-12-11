{{- define "base.name" -}}
{{- if eq . "platform-iam" -}}platform-base-iam{{- else -}}base-{{ . }}{{- end -}}
{{- end -}}

{{- define "base.config" -}}
{{- $s := .shared -}}
{{- $ns := .root.Release.Namespace -}}
{{- $env := default (trimSuffix "-base" $ns) .root.Values.environment -}}
{{- $cfg := dict "server" (dict "env" $ns) -}}
{{- if eq .name "base-iam" -}}
{{- $_ := set $cfg "manageAuth" (dict "type" "iam" "addr" .platformIAMAddr "tenantID" "1000") -}}
{{- else if eq .name "platform-base-iam" -}}
{{- $_ := set $cfg "extra" (dict "disable_join_openings" true) -}}
{{- end -}}
{{- $ports := .spec.ports -}}
{{- range $role, $port := $ports -}}
{{- if and (has $.service (list "audit" "notify" "safe")) (ne $role "grpc") -}}
{{- $_ := set $cfg.server (ternary "httpManage" "httpPortal" (eq $role "manage")) (dict "addr" (printf "0.0.0.0:%v" $port) "timeout" "15s") -}}
{{- end -}}
{{- end -}}
{{- if $s.otlp -}}
{{- $_ := set $cfg "logger" (dict "provider" "otel" "alsoStd" true "insecure" false "endpoint" $s.otlp) -}}
{{- $_ := set $cfg "trace" (dict "service" .name "env" $ns "insecure" false "samplingRate" 0.1 "endpoint" $s.otlp) -}}
{{- $_ := set $cfg "metrics" (dict "service" .name "env" $ns "insecure" false "endpoint" $s.otlp) -}}
{{- end -}}
{{- if eq .service "audit" -}}
{{- $project := required "启用 audit 时须配置 shared.auditProject，与 Collector 一致" $s.auditProject -}}
{{- $tls := dict "endpoint" $s.collector "serverName" (first (splitList ":" $s.collector)) "caFile" "/run/audit-client/ca.crt" "certFile" "/run/audit-client/tls.crt" "keyFile" "/run/audit-client/tls.key" "timeoutSeconds" 10 -}}
{{- $_ := set $cfg "extra" (dict "producer" (dict "project" $project) "audit" (dict "defaultDestination" $s.auditDestination "destinations" (dict $s.auditDestination $tls))) -}}
{{- end -}}
{{- if has .service (list "safe" "notify") -}}
{{- $_ := set $cfg "extra" (dict "project" $env) -}}
{{- end -}}
{{- $data := dict -}}
{{- if has "redis" .spec.infrastructure -}}
{{- $db := $s.redisDB -}}
{{- if eq $db nil -}}
{{- $defaults := dict "dev" 0 "test" 5 "poc" 10 -}}
{{- if not (hasKey $defaults $env) -}}{{ fail "请为当前环境设置 shared.redisDB" }}{{- end -}}
{{- $db = get $defaults $env -}}
{{- end -}}
{{- $_ := set $data "redis" (dict "addr" $s.redis "isSingle" true "db" $db) -}}
{{- $_ := set $data "cache" (dict "prefix" (printf "%s-base:%s:" $env .name)) -}}
{{- end -}}
{{- if has "temporal" .spec.infrastructure -}}
{{- $_ := set $cfg "workflow" (dict "hostPort" $s.temporal "namespace" (default $ns $s.temporalNamespace)) -}}
{{- end -}}
{{- if has "search" .spec.infrastructure -}}
{{- $_ := set $data "search" (dict "addr" $s.search "prefix" (printf "%s_" $ns)) -}}
{{- end -}}
{{- if has "objectStore" .spec.infrastructure -}}
{{- $bucket := pick $s.objectStore "endpoint" "bucket" "region" -}}
{{- if eq .service "static" -}}
{{- $_ := set $cfg "extra" (dict "storage" (dict "use_platform" true "platform" (dict "provider" "custom" "bucket" $bucket))) -}}
{{- else if eq .service "artifact" -}}
{{- $_ := set $cfg "extra" (dict "credentials" (dict "artifact-s3" "file:///run/base-secret/artifact-s3") "initStorageProfiles" (dict "data" (list (merge (dict "code" "files" "name" "平台文件" "credentialRef" "config://artifact-s3") $bucket)))) -}}
{{- else -}}
{{- $_ := set $data "objectStore" (merge (dict "mode" "s3" "provider" "custom") $s.objectStore) -}}
{{- end -}}
{{- end -}}
{{- if $data -}}{{- $_ := set $cfg "data" $data -}}{{- end -}}
{{- if $s.services -}}{{- $_ := set $cfg "services" $s.services -}}{{- end -}}
{{- mustMergeOverwrite $cfg (deepCopy $s.config) (deepCopy (.item.config | default dict)) | toYaml -}}
{{- end -}}
