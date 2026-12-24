{{/* 网关和 Nginx 共用页面来源策略。员工登录回调包含临时授权码。 */}}
{{- define "web.referrerPolicy" -}}
{{- if . -}}no-referrer{{- else -}}same-origin{{- end -}}
{{- end -}}

{{/* 员工和成员域名共用 tenant.SiteIDLabel 编码，分别绑定 -t 和 -m。 */}}
{{- define "web.validateSites" -}}
{{- $staff := .Values.staffSite | default dict -}}
{{- $member := .Values.memberSite | default dict -}}
{{- if and $staff.enabled $member.enabled }}{{ fail "同一个站点不能同时作为员工站和成员站" }}{{ end -}}
{{- if omit $member "enabled" "tenantID" "realm" }}{{ fail "memberSite 仅支持 enabled、tenantID 和 realm" }}{{ end -}}
{{- if omit $staff "enabled" "tenantID" "realm" "seller" "finance" "passwordChange" "thirdPartyLogin" }}{{ fail "staffSite 含未知配置" }}{{ end -}}
{{- range $key := list "seller" "finance" "passwordChange" "thirdPartyLogin" -}}
  {{- if and (hasKey $staff $key) (not (kindIs "bool" (get $staff $key))) }}{{ fail (printf "staffSite.%s 必须是布尔值" $key) }}{{ end -}}
{{- end -}}
{{- range $kind, $s := dict "t" $staff "m" $member -}}
  {{- if and (hasKey $s "enabled") (not (kindIs "bool" $s.enabled)) }}{{ fail "独立站 enabled 必须是布尔值" }}{{ end -}}
  {{- if not $s.enabled -}}
    {{- if or $s.seller $s.finance $s.passwordChange $s.thirdPartyLogin $s.tenantID $s.realm }}{{ fail "配置独立站参数须显式启用对应站点" }}{{ end -}}
  {{- else -}}
    {{- if ne $.Values.mode "nginx" }}{{ fail "独立站需要 nginx 模式的对应镜像" }}{{ end -}}
    {{- if not (regexMatch "^[a-z][a-z0-9-]*-web$" $.Release.Namespace) }}{{ fail "独立站需要部署到 <环境>-web 命名空间" }}{{ end -}}
    {{- $id := $s.tenantID -}}
    {{- if not (and (kindIs "string" $id) (regexMatch "^[!-~]{1,15}$" $id) (ne $id "0") (not (hasPrefix "r:" $id)) (not (contains "*" $id)) (not (contains "$" $id))) -}}
      {{- fail "独立站 tenantID 必须为有效租户 ID 字符串" -}}
    {{- end -}}
    {{- if not (and (kindIs "string" $s.realm) (regexMatch "^[a-z][a-z0-9-]{1,30}$" $s.realm)) }}{{ fail "独立站 realm 必须为具体渠道" }}{{ end -}}
    {{- $label := $id -}}
    {{- if or (hasPrefix "id-" $label) (not (regexMatch "^[a-z0-9]([a-z0-9-]*[a-z0-9])?$" $label)) -}}
      {{- $label = printf "id-%x" $label -}}
    {{- end -}}
    {{- $prefix := printf "%s-%s." $label $kind -}}
    {{- $host := first $.Values.hosts -}}
    {{- $suffix := trimPrefix $prefix $host -}}
    {{- if or (ne (len $.Values.hosts) 1) (not (hasPrefix $prefix $host)) (gt (len $host) 253) (gt (len $suffix) (ternary 216 247 (eq $kind "t"))) -}}
      {{- fail (printf "独立站须且仅须一个与 tenantID 匹配的 -%s 默认域名" $kind) -}}
    {{- end -}}
    {{- if or (and (eq $kind "m") (not (contains "." $suffix))) (regexMatch "^([0-9]{1,3}[.]){3}[0-9]{1,3}$" $suffix) }}{{ fail "独立站后缀必须与后端 DNS 后缀一致" }}{{ end -}}
    {{- range splitList "." $host }}{{ if gt (len .) 63 }}{{ fail "独立站域名标签过长" }}{{ end }}{{ end -}}
  {{- end -}}
{{- end -}}
{{- end -}}

{{/* 旧修订的回滚钩子只能清理当时声明的 ID。只在同一类站点内升级，并核对旧站的回收清单。 */}}
{{- define "web.previousRules" -}}
{{- $ids := dict -}}
{{- if .Release.IsUpgrade -}}
  {{- $old := lookup "v1" "ConfigMap" .Release.Namespace (printf "%s-routes" .Release.Name) -}}
  {{- if $old -}}
    {{- $rules := (index $old.data "apply.json" | fromJson).rules -}}
    {{- $remove := (index $old.data "remove.json" | fromJson).rules -}}
    {{- if not (and $rules $remove) }}{{ fail "无法核对原站点路由，请先检查旧发布" }}{{ end -}}
    {{- $staff := (.Values.staffSite | default dict).enabled -}}
    {{- $member := (.Values.memberSite | default dict).enabled -}}
    {{- $cleanup := dict -}}
    {{- range $remove }}{{ if not .enabled }}{{ $_ := set $cleanup .id true }}{{ end }}{{ end -}}
    {{- if and (or $staff $member) (eq (len $rules) 1) }}{{ fail "普通站不能原地切换为独立站，请使用新的 release" }}{{ end -}}
    {{- range $rules -}}
      {{- if not (hasKey $cleanup .id) }}{{ fail "原站点回收清单不完整" }}{{ end -}}
      {{- $_ := set $ids .id true -}}
      {{- $v := .value | default dict -}}
      {{- if and (has "/api/base/tenant/portal/site/current" ($v.uris | default list)) (not $staff) }}{{ fail "升级需保留原员工站绑定" }}{{ end -}}
      {{- if and (has "/api/shared/frontend/portal/public/app/byDomain" ($v.uris | default list)) (not $member) }}{{ fail "升级需保留原成员站绑定" }}{{ end -}}
      {{- if and (ne .id $.Release.Name) .enabled (not (deepEqual $v.hosts $.Values.hosts)) }}{{ fail "独立站升级须保留原域名" }}{{ end -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- mustToJson $ids -}}
{{- end -}}

{{/* 独立站只转发同一服务、同一 HTTP 方法下的精确路径。无此方法时回收原规则。 */}}
{{- define "web.siteRule" -}}
{{- if eq .id .root.Release.Name }}{{ fail "独立站规则 ID 与页面路由冲突" }}{{ end -}}
{{- $rule := dict "id" .id "resource" "routes" "enabled" (not (empty .paths)) -}}
{{- if .paths -}}
  {{- $uris := list -}}
  {{- range .paths -}}
    {{- if not (regexMatch "^[a-zA-Z0-9_-]+(/[a-zA-Z0-9_-]+)*$" .) }}{{ fail (printf "独立站仅允许精确 API 路径 %q" .) }}{{ end -}}
    {{- $uris = append $uris (printf "/api/%s/%s/%s/%s" $.tier $.service $.listener .) -}}
  {{- end -}}
  {{- $host := printf "%s-%s.%s-%s.svc.%s" .tier .service (trimSuffix "-web" .root.Release.Namespace) .tier .root.Values.clusterDomain -}}
  {{- $node := dict "host" $host "port" .port "weight" 1 -}}
  {{- $upstream := dict "type" "roundrobin" "nodes" (list $node) "retries" 0 -}}
  {{- if .timeout }}{{ $_ := set $upstream "timeout" .timeout }}{{ end -}}
  {{- $_ := set $rule "value" (dict "hosts" .root.Values.hosts "uris" $uris "methods" (list .method) "priority" 20 "vars" (list (list "scheme" "==" "https")) "upstream" $upstream "plugins" .plugins) -}}
{{- end -}}
{{- mustToJson $rule -}}
{{- end -}}

{{/* 上架 ID 是唯一的动态段。分别约束智能体名片和会话的方法、完整 URI，复用站点身份头过滤。 */}}
{{- define "web.publicationRoutes" -}}
{{- $rules := list -}}
{{- $prefix := printf "/api/shared/ai/%s/agentPublication/" .listener -}}
{{- range $method := list "GET" "POST" -}}
  {{- $id := printf "a2a-%s" (trunc 28 (sha256sum (printf "%s/%s/%s" $.root.Release.Name $.listener $method))) -}}
  {{- $args := dict "root" $.root "id" $id "tier" "shared" "service" "ai" "listener" $.listener "method" $method "paths" (list "agentPublication") "port" $.port "plugins" $.plugins "timeout" (dict "connect" 5 "send" 60 "read" 610) -}}
  {{- $rule := include "web.siteRule" $args | fromJson -}}
  {{- $action := ternary "agent-card[.]json" "a2a" (eq $method "GET") -}}
  {{- $pattern := printf "^%s[A-Za-z0-9_-]+/%s$" $prefix $action -}}
  {{- $_ := set $rule.value "uris" (list (printf "%s*" $prefix)) -}}
  {{- $_ := set $rule.value "vars" (append $rule.value.vars (list "uri" "~~" $pattern)) -}}
  {{- $rules = append $rules $rule -}}
{{- end -}}
{{- mustToJson $rules -}}
{{- end -}}
