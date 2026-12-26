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
{{- $bucket := pick $s.objectStore "endpoint" "bucket" "region" "dir" "publicDir" "internalEndpoint" "internalEndpointPathStyle" "signingEndpoint" "cdnHost" -}}
{{- if eq .service "static" -}}
{{- $_ := set $cfg "extra" (dict "storage" (dict "use_platform" true "platform" (dict "provider" "custom" "bucket" $bucket))) -}}
{{- else if eq .service "artifact" -}}
{{- $_ := set $cfg "extra" (dict "credentials" (dict "artifact-s3" "file:///run/base-secret/artifact-s3") "initStorageProfiles" (dict "data" (list (merge (dict "code" "files" "name" "平台文件" "credentialRef" "config://artifact-s3") $bucket)))) -}}

{{- end -}}
{{- end -}}
{{- /* 业务服务仅持有 Static 客户端。依赖在请求时解析，避免 IAM 与 Static 启动时相互等待。 */ -}}
{{- $staticClient := has .service (list "static" "iam" "tenant" "user" "dataset" "analysis" "device") -}}
{{- if $staticClient -}}
{{- $owner := printf "base-%s" .service -}}
{{- range $s.storagePrefixes -}}
{{- if hasPrefix "static://" (lower (trim .)) }}{{ fail "shared.storagePrefixes 只接受受信域名或 URL 前缀，受管路径由服务自动注入" }}{{ end -}}
{{- end -}}
{{- $prefixes := concat (list (printf "static://managed/%s" $owner)) ($s.storagePrefixes | default list) -}}
{{- $store := dict "mode" "static" "service" $owner "s3Presign" (dict "confirmTemporary" true "matchPrefixes" $prefixes) -}}
{{- if $s.objectStore.endpoint -}}{{- $_ := set $store "host" $s.objectStore.endpoint -}}{{- end -}}
{{- $_ := set $data "objectStore" $store -}}
{{- end -}}
{{- if $data -}}{{- $_ := set $cfg "data" $data -}}{{- end -}}
{{- if $s.services -}}{{- $_ := set $cfg "services" $s.services -}}{{- end -}}
{{- if .spec.tenantValidity -}}
{{- $_ := set $cfg "tenantValidity" (deepCopy .root.Values.tenantValidity) -}}
{{- else if eq .service "subscription" -}}
{{- $_ := set $cfg "tenantValidity" (pick .root.Values.tenantValidity "disabled") -}}
{{- end -}}
{{- $merged := mustMergeOverwrite $cfg (deepCopy $s.config) (deepCopy (.item.config | default dict)) -}}
{{- if eq .service "payment" -}}
{{- $iam := get $s.services "base-iam" -}}
{{- if eq $iam .platformIAMAddr -}}{{ fail "支付的平台和租户 IAM 地址必须独立" }}{{- end -}}
{{- $_ := set $merged "services" (pick $s.services "base-audit" "base-tenant" "base-static" "base-subscription") -}}
{{- $_ := set $merged "manageAuth" (dict "type" "iam" "addr" .platformIAMAddr "tenantID" "1000") -}}
{{- $_ := set $merged "portalAuth" (dict "type" "iam" "addr" $iam) -}}
{{- $mtls := dict "certFile" "/run/base-secret/service.crt" "keyFile" "/run/base-secret/service.key" "clientCAFile" "/run/base-secret/ca.crt" -}}
{{- $_ := set $merged.server "grpc" (dict "mtls" $mtls) -}}
{{- if and .root.Values.gateway.managed .item.callbackHost (dig "routes" "callback" true .item) -}}
{{- $_ := set $merged "extra" (dict "callbackBaseURL" (printf "https://%s" .item.callbackHost)) -}}
{{- end -}}
{{- end -}}
{{- if eq .service "eval" -}}
{{- $peers := $merged.services | default dict -}}
{{- $_ := set $merged "manageAuth" (dict "type" "iam" "addr" .platformIAMAddr "tenantID" "1000") -}}
{{- $_ := set $merged "portalAuth" (dict "type" "iam" "addr" (default "base-iam:10006" (get $peers "base-iam"))) -}}
{{- $grpc := $merged.server.grpc | default dict -}}
{{- $_ := set $grpc "mtls" (dict "certFile" "/run/base-secret/eval.crt" "keyFile" "/run/base-secret/eval.key" "clientCAFile" "/run/base-secret/eval-ca.crt") -}}
{{- $_ := set $merged.server "grpc" $grpc -}}
{{- $extra := $merged.extra | default dict -}}
{{- $_ := set $extra "keyFile" "/run/base-secret/eval-fields.json" -}}
{{- $_ := set $merged "extra" $extra -}}
{{- end -}}
{{- if eq .service "model" -}}
{{- $peers := deepCopy ($merged.services | default dict) -}}
{{- $_ := set $peers "base-subscription-credits" "base-subscription:15011" -}}
{{- $_ := set $merged "services" $peers -}}
{{- $_ := set $merged "manageAuth" (dict "type" "iam" "addr" .platformIAMAddr "tenantID" "1000") -}}
{{- $_ := set $merged "portalAuth" (dict "type" "iam" "addr" (default "base-iam:10006" (get $peers "base-iam"))) -}}
{{- $grpc := $merged.server.grpc | default dict -}}
{{- $_ := set $grpc "mtls" (dict "certFile" "/run/base-secret/model.crt" "keyFile" "/run/base-secret/model.key" "clientCAFile" "/run/base-secret/model-ca.crt") -}}
{{- $_ := set $merged.server "grpc" $grpc -}}
{{- $extra := $merged.extra | default dict -}}
{{- $_ := set $extra "creditsTLS" (dict "certFile" "/run/base-secret/credits.crt" "keyFile" "/run/base-secret/credits.key" "caFile" "/run/base-secret/credits-ca.crt" "serverName" "base-subscription") -}}
{{- $_ := set $merged "extra" $extra -}}
{{- end -}}
{{- if (.root.Values.services.knowledge | default dict).enabled -}}
{{- $knowledgeMTLS := dict "certFile" "/run/base-secret/knowledge.crt" "keyFile" "/run/base-secret/knowledge.key" "clientCAFile" "/run/base-secret/knowledge-ca.crt" -}}
{{- $extra := $merged.extra | default dict -}}
{{- if eq .service "knowledge" -}}
{{- $sharedNamespace := default (printf "%s-shared" $env) .root.Values.sharedNamespace -}}
{{- $peers := deepCopy ($merged.services | default dict) -}}
{{- /* 只在回源或视频处理时访问。显式留空可关闭镜像内的默认地址。 */ -}}
{{- if not (hasKey $peers "shared-studio") -}}
{{- $_ := set $peers "shared-studio" (printf "shared-studio.%s.svc.%s:10208" $sharedNamespace .root.Values.clusterDomain) -}}
{{- end -}}
{{- if not (hasKey $peers "base-analysis") -}}
{{- $_ := set $peers "base-analysis" (ternary "base-analysis:10015" "" (dig "analysis" "enabled" false .root.Values.services)) -}}
{{- end -}}
{{- /* 必须使用部署就绪检查解析的工作流专用地址。 */ -}}
{{- $_ := set $peers "base-workflow" (get $s.services "base-workflow") -}}
{{- $_ := set $merged "services" $peers -}}
{{- $_ := set $merged "manageAuth" (dict "type" "iam" "addr" .platformIAMAddr "tenantID" "1000") -}}
{{- $_ := set $merged "portalAuth" (dict "type" "iam" "addr" (default "base-iam:10006" (get $peers "base-iam"))) -}}
{{- $_ := set $merged.server "grpc" (dict "mtls" $knowledgeMTLS) -}}
{{- $_ := set $extra "runtimeTLS" (dict "certFile" $knowledgeMTLS.certFile "keyFile" $knowledgeMTLS.keyFile "caFile" $knowledgeMTLS.clientCAFile "serverNames" (dict "base-workflow" "base-workflow" "shared-studio" "shared-studio" "base-analysis" "base-analysis")) -}}
{{- $_ := set $merged "extra" $extra -}}
{{- else if eq .service "workflow" -}}
{{- if $extra.runtimeCallers -}}
{{- $_ := set $extra "runtimeCallers" (append $extra.runtimeCallers "base-knowledge" | uniq) -}}
{{- end -}}
{{- $_ := set $extra "knowledgeGRPC" (dict "addr" "0.0.0.0:14010" "mtls" $knowledgeMTLS) -}}
{{- $_ := set $merged "extra" $extra -}}
{{- end -}}
{{- end -}}
{{- $_ := set $merged "project" (default (printf "oipivot-%s" $env) .root.Values.project) -}}
{{- $validity := $merged.tenantValidity | default dict -}}
{{- if eq .service "subscription" -}}
{{- $purchase := .root.Values.subscriptionPurchase -}}
{{- $extra := $merged.extra | default dict -}}
{{- if hasKey $extra "credits" -}}{{- fail "请用 services.model.enabled 配置点数入口" -}}{{- end -}}
{{- if (.root.Values.services.model | default dict).enabled -}}
{{- $tls := dict "certFile" "/run/base-secret/credits.crt" "keyFile" "/run/base-secret/credits.key" "clientCAFile" "/run/base-secret/credits-ca.crt" -}}
{{- $_ := set $extra "credits" (dict "addr" "0.0.0.0:15011" "mtls" $tls) -}}
{{- $_ := set $merged "extra" $extra -}}
{{- end -}}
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
{{- if and $staticClient (not (hasKey $services "base-static")) -}}
{{- $_ := set $services "base-static" (printf "base-static.%s.svc.%s:10004" $ns .root.Values.clusterDomain) -}}
{{- $_ := set $merged "services" $services -}}
{{- end -}}
{{- $address := default (get $services "base-subscription") .root.Values.subscriptionAddress -}}
{{- $_ := unset $services "base-subscription" -}}
{{- if or (and .spec.tenantValidity (not $validity.disabled)) (and (eq .service "static") (or $address .root.Values.services.subscription.enabled)) -}}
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
