{{/* 仅信任站点绑定，先剔除浏览器传来的身份头，再写入固定租户和渠道。 */}}
{{- define "web.staffFilter" -}}
return function()
  local headers, err = ngx.req.get_headers()
  if err then return ngx.exit(400) end
  local app = headers["x-md-global-app"]
  local keep = {["host"]=true,["content-type"]=true,["content-length"]=true,["authorization"]=true,["x-tenant-validity"]=true,["user-agent"]=true,["x-md-global-client-id"]=true,["x-md-global-language"]=true,["accept-language"]=true}
  if ngx.var.uri:find("/agentPublication/", 1, true) then
    keep["accept"], keep["a2a-version"], keep["a2a-extensions"] = true, true, true
  end
  for name in pairs(headers) do
    if not keep[string.lower(name)] then ngx.req.clear_header(name) end
  end
  if app ~= "workspace-app" and app ~= "personal" and app ~= "console" then app = "workspace" end
  ngx.req.set_header("X-Md-Global-App", app)
  ngx.req.set_header("X-Md-Global-Tenantid", {{ .tenantID | quote }})
  ngx.req.set_header("X-Md-Global-Realm", {{ .realm | quote }})
end
{{- end -}}

{{- define "web.staffRoutes" -}}
{{- $s := .root.Values.staffSite -}}
{{- $rules := list -}}
{{- $plugins := dict "serverless-pre-function" (dict "phase" "rewrite" "functions" (list (include "web.staffFilter" $s))) "response-rewrite" (dict "headers" (dict "remove" (list "Set-Cookie"))) -}}
{{- $catalog := required "缺少 staff-http.yaml" (.root.Files.Get "staff-http.yaml") | fromYaml -}}
{{- if hasKey $catalog "Error" }}{{ fail $catalog.Error }}{{ end -}}
{{- range $group, $spec := $catalog -}}
  {{- $parts := splitList "-" $group -}}
  {{- $tier := first $parts -}}
  {{- $service := index $parts 1 -}}
  {{- $method := upper (last $parts) -}}
  {{- $listener := ternary "portal" "manage" (or (eq $tier "base") (eq $service "payment")) -}}
  {{- $paths := $spec.paths | default list -}}
  {{- range $cap := list "seller" "finance" "passwordChange" "thirdPartyLogin" -}}
    {{- if get $s $cap }}{{ $paths = concat $paths (get $spec $cap | default list) }}{{ end -}}
  {{- end -}}
  {{- /* 只沿用本 release 旧清单中已存在的手工 ID，禁止跨站复制前缀。 */ -}}
  {{- $id := printf "staff-%s" (trunc 26 (sha256sum (printf "%s/%s" $.root.Release.Name $group))) -}}
  {{- range $old, $_ := $.previous -}}
    {{- if and (ne $old $.root.Release.Name) (hasSuffix (printf "-%s" $group) $old) }}{{ $id = $old }}{{ end -}}
  {{- end -}}
  {{- if eq $group "shared-ai-post" -}}
    {{- $routes := include "web.publicationRoutes" (dict "root" $.root "listener" $listener "port" $spec.port "plugins" $plugins) | fromJsonArray -}}
    {{- $rules = concat $rules $routes -}}
  {{- end -}}
  {{- $args := dict "root" $.root "id" $id "tier" $tier "service" $service "listener" $listener "method" $method "paths" (uniq $paths) "port" $spec.port "plugins" $plugins -}}
  {{- /* 同步试跑仅首次成功响应携带答案。上游须留出两轮推理和终态提交的时间。 */ -}}
  {{- if eq $group "shared-ai-trial-post" }}{{ $_ := set $args "timeout" (dict "connect" 5 "send" 60 "read" 120) }}{{ end -}}
  {{- $rules = append $rules (include "web.siteRule" $args | fromJson) -}}
{{- end -}}
{{- mustToJson $rules -}}
{{- end -}}
