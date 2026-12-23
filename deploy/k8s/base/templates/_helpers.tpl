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
{{- if .spec.tenantValidity -}}
{{- $_ := set $cfg "tenantValidity" (deepCopy .root.Values.tenantValidity) -}}
{{- else if eq .service "subscription" -}}
{{- $_ := set $cfg "tenantValidity" (pick .root.Values.tenantValidity "disabled") -}}
{{- end -}}
{{- $merged := mustMergeOverwrite $cfg (deepCopy $s.config) (deepCopy (.item.config | default dict)) -}}
{{- $_ := set $merged "project" (default (printf "oipivot-%s" $env) .root.Values.project) -}}
{{- $validity := $merged.tenantValidity | default dict -}}
{{- if eq .service "subscription" -}}
{{- $purchase := .root.Values.subscriptionPurchase -}}
{{- $extra := $merged.extra | default dict -}}
{{- if hasKey $extra "commerce" -}}{{- fail "请用 subscriptionPurchase 配置订阅商业入口" -}}{{- end -}}
{{- if $purchase.enabled -}}
{{- $mtls := dict "certFile" "/run/base-secret/commerce.crt" "keyFile" "/run/base-secret/commerce.key" "clientCAFile" "/run/base-secret/commerce-ca.crt" -}}
{{- $_ := set $extra "commerce" (dict "enabled" true "addr" "0.0.0.0:13011" "shops" $purchase.shops "mtls" $mtls) -}}
{{- $_ := set $merged "extra" $extra -}}
{{- end -}}
{{- if omit $validity "allowedIssuers" "disabled" -}}{{- fail "核验端 tenantValidity 仅支持 allowedIssuers、disabled。密钥请写入运行时 Secret" -}}{{- end -}}
{{- if and (not $validity.disabled) (has .root.Values.tenantValidity.mode (list "header" "cookie")) -}}
{{- $_ := set $validity "key" "file:///run/base-secret/signer.pem" -}}
{{- end -}}
{{- else if omit $validity "disabled" "mode" "ttlSeconds" "observeOnly" -}}
{{- fail "调用端 tenantValidity 仅支持 disabled、mode、ttlSeconds、observeOnly。密钥请写入运行时 Secret" -}}
{{- end -}}
{{- /* 订阅仅运行时按需访问。审计是订阅的启动依赖，不能在 init container 反向等待。租户服务不核验订阅。 */ -}}
{{- $services := $merged.services | default dict -}}
{{- $address := default (get $services "base-subscription") .root.Values.subscriptionAddress -}}
{{- $_ := unset $services "base-subscription" -}}
{{- if and .spec.tenantValidity (not $validity.disabled) -}}
{{- if and (not $address) (not .root.Values.services.subscription.enabled) -}}
{{- fail (printf "%s 已接入租户有效期校验，请启用 services.subscription、设置 subscriptionAddress 或显式设置 tenantValidity.disabled=true" .name) -}}
{{- end -}}
{{- $_ := set $services "base-subscription" (default (printf "base-subscription.%s.svc.%s:10011" $ns .root.Values.clusterDomain) $address) -}}
{{- $_ := set $merged "services" $services -}}
{{- if has $validity.mode (list "header" "cookie") -}}
{{- $_ := set $validity "key" "file:///run/base-secret/verifier.pem" -}}
{{- end -}}
{{- end -}}
{{- /* 平台与业务 IAM 共用镜像，省略配置会默认启用，必须显式关闭。 */ -}}
{{- if eq .name "platform-base-iam" -}}
{{- $_ := set $merged "tenantValidity" (dict "disabled" true) -}}
{{- else if and (not .spec.tenantValidity) (ne .service "subscription") -}}
{{- $_ := unset $merged "tenantValidity" -}}
{{- end -}}
{{- toYaml $merged -}}
{{- end -}}
