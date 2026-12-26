{{/* 支付的管理端和员工端分属两个 IAM。回调与员工同端口，分别按域名、路径和允许的请求头匹配。 */}}
{{- define "base.paymentRoutes" -}}
{{- $root := .root -}}
{{- $item := .item -}}
{{- $gateway := $root.Values.gateway -}}
{{- $hosts := dict "manage" $item.platformHost "portal" $item.employeeHost "callback" $item.callbackHost -}}
{{- if $item.enabled -}}
{{- $seen := list -}}
{{- range $role, $host := $hosts -}}
{{- if $host -}}
{{- if or (not (kindIs "string" $host)) (gt (len $host) 253) (not (regexMatch "^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$" $host)) (has $host $seen) -}}
{{- fail "支付平台、员工与签名回调须使用互不相同的具体小写域名" -}}
{{- end -}}
{{- $seen = append $seen $host -}}
{{/* 支付可与对应的站点精确路由同域，禁止与通用服务域名、其他身份站点或通配域名混用。 */}}
{{- $blocked := concat $gateway.manageHosts $gateway.portalHosts $gateway.platformManageHosts $gateway.platformPortalHosts -}}
{{- if ne $role "manage" }}{{ $blocked = concat $blocked $gateway.platformSiteHosts }}{{ end -}}
{{- if ne $role "portal" }}{{ $blocked = concat $blocked $gateway.tenantSiteHosts }}{{ end -}}
{{- range $other := $blocked -}}
{{- $name := trimSuffix "." (lower (trim $other)) -}}
{{- if or (eq $name $host) (and (hasPrefix "*" $name) (hasSuffix (trimPrefix "*" $name) $host)) -}}
{{- fail "支付仅可使用对应站点或独立的具体小写域名，不能与通用入口重合" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $rules := list -}}
{{- range $role, $host := $hosts -}}
{{- $rule := dict "id" (printf "base-payment-%s" $role) "enabled" false "resource" "routes" -}}
{{- if and $item.enabled $host (dig "routes" $role true $item) -}}
{{- $route := index $.roles $role -}}
{{- $port := required "缺少支付 HTTP 端口" (index $.spec.ports $route.listener) -}}
{{- $node := dict "host" (printf "base-payment.%s.svc.%s" $root.Release.Namespace $root.Values.clusterDomain) "port" $port "weight" 1 -}}
{{- $prefix := printf "/api/base/payment/%s/" $role -}}
{{- $uris := list -}}
{{- $vars := list (list "scheme" "==" "https") -}}
{{- $keep := list "host" "content-type" "content-length" -}}
{{- $app := "" -}}
{{- if eq $role "callback" -}}
{{- $uris = list (printf "%s*" $prefix) -}}
{{- $pattern := required "缺少支付回调路径约束" $route.pattern -}}
{{- $vars = append $vars (list "request_uri" "~~" (printf "^%s%s$" $prefix $pattern)) -}}
{{- $keep = concat $keep (list "stripe-signature" "wechatpay-serial" "wechatpay-timestamp" "wechatpay-nonce" "wechatpay-signature" "wechatpay-signature-type") -}}
{{- else -}}
{{- range $path := required "缺少支付 HTTP 路径清单" $route.paths -}}
{{- $uris = append $uris (printf "%s%s" $prefix $path) -}}
{{- end -}}
{{- $keep = concat $keep (list "authorization" "user-agent" "accept" "accept-language" "x-md-global-client-id" "x-md-global-language") -}}
{{- if eq $role "portal" -}}
{{- $keep = concat $keep (list "x-md-global-tenantid" "x-md-global-realm" "x-tenant-validity") -}}
{{- $app = `local app = headers["x-md-global-app"]
  if app ~= "workspace-app" and app ~= "personal" and app ~= "console" then app = "workspace" end
  ngx.req.set_header("X-Md-Global-App", app)` -}}
{{- else -}}
{{- $app = `ngx.req.set_header("X-Md-Global-App", "platform")
  ngx.req.set_header("X-Md-Global-Tenantid", "1000")` -}}
{{- end -}}
{{- end -}}
{{- $entries := list -}}
{{- range $name := $keep -}}{{- $entries = append $entries (printf "[%q]=true" $name) -}}{{- end -}}
{{- $filter := printf `return function()
  local headers, err = ngx.req.get_headers()
  if err then return ngx.exit(400) end
  local keep = {%s}
  for name in pairs(headers) do
    if not keep[string.lower(name)] then ngx.req.clear_header(name) end
  end
  %s
end` (join "," $entries) $app -}}
{{- $plugins := dict "serverless-pre-function" (dict "phase" "rewrite" "functions" (list $filter)) -}}
{{- $upstream := dict "type" "roundrobin" "scheme" "http" "pass_host" "pass" "nodes" (list $node) -}}
{{- $value := dict "hosts" (list $host) "uris" $uris "methods" (list "POST") "vars" $vars "priority" 20 "plugins" $plugins "upstream" $upstream -}}
{{- $_ := set $rule "value" $value -}}
{{- $_ := set $rule "enabled" true -}}
{{- end -}}
{{- $rules = append $rules $rule -}}
{{- if eq $role "callback" -}}
{{/* 授权回跳仅开放独立 GET。保留查询串供支付服务验证，网关访问日志只记录 $uri。 */}}
{{- $redirect := deepCopy $rule -}}
{{- $_ := set $redirect "id" "base-payment-alipay-authorize" -}}
{{- if $rule.enabled -}}
{{- $path := printf "/api/base/payment/callback/%s" (required "缺少支付宝授权路径" $.roles.callback.authorize) -}}
{{- $_ := set $redirect.value "uris" (list $path) -}}
{{- $_ := set $redirect.value "methods" (list "GET") -}}
{{/* 网关全局安全模板会重写 Referrer-Policy。授权回跳禁止缓存，也不能将含授权码的 URL 作为来源传给同源页面。 */}}
{{- $privacy := dict "Referrer-Policy" "no-referrer" "Cache-Control" "no-store" -}}
{{- $_ := set $redirect.value.plugins "response-rewrite" (dict "headers" (dict "set" $privacy)) -}}
{{- $_ := set $redirect.value "vars" (list (list "scheme" "==" "https") (list "request_uri" "~~" (printf "^%s[?][^#\\s]{1,4096}$" $path))) -}}
{{- end -}}
{{- $rules = append $rules $redirect -}}
{{- end -}}
{{- end -}}
{{- toJson $rules -}}
{{- end -}}
