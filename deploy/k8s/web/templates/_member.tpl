{{/* 只信任部署绑定。成员当前身份由后端核验，员工和平台的身份头一律丢弃。 */}}
{{- define "web.memberFilter" -}}
return function()
  local headers, err = ngx.req.get_headers()
  if err then return ngx.exit(400) end
  local keep = {["host"]=true,["content-type"]=true,["content-length"]=true,["authorization"]=true,["x-tenant-validity"]=true,["user-agent"]=true,["x-md-global-client-id"]=true,["x-md-global-language"]=true,["x-md-global-identity"]=true}
  {{- if eq .service "calendar" }}
  keep["idempotency-key"] = true
  {{- end }}
  if ngx.var.uri:find("/agentPublication/", 1, true) then
    keep["accept"], keep["a2a-version"], keep["a2a-extensions"] = true, true, true
  end
  for name in pairs(headers) do
    if not keep[string.lower(name)] then ngx.req.clear_header(name) end
  end
  ngx.req.set_header("X-Md-Global-Tenantid", {{ .site.tenantID | quote }})
  ngx.req.set_header("X-Md-Global-Realm", {{ .site.realm | quote }})
  ngx.req.set_header("Accept-Language", headers["x-md-global-language"])
end
{{- end -}}

{{- define "web.memberRoutes" -}}
{{- $rules := list -}}
{{- $routes := required "缺少 shared-http.yaml" (.Files.Get "shared-http.yaml") | fromYaml -}}
{{- $services := required "缺少 shared-services.yaml" (.Files.Get "shared-services.yaml") | fromYaml -}}
{{- $members := required "缺少 member-http.yaml" (.Files.Get "member-http.yaml") | fromYaml -}}
{{- range $doc := list $routes $services $members -}}
  {{- if hasKey $doc "Error" }}{{ fail $doc.Error }}{{ end -}}
{{- end -}}
{{- range $service, $spec := $members -}}
  {{- $binding := index $services $service | default dict -}}
  {{- $port := required (printf "缺少 shared-%s Portal 端口" $service) (dig "ports" "portal" nil $binding) -}}
  {{- $paths := $spec.paths -}}
  {{- if not $paths -}}
    {{- $api := (index $routes $service | default dict).portal -}}
    {{- if or (ne $api.listener "portal") (ne $api.upstreamPrefix "portal") (not $api.paths) -}}
      {{- fail (printf "shared-%s 缺少明确的成员 Portal 路径" $service) -}}
    {{- end -}}
    {{- $paths = $api.paths -}}
  {{- end -}}
  {{- $get := $spec.get | default list -}}
  {{- range $get }}{{ if not (has . $paths) }}{{ fail (printf "成员站 GET 路径未登记 %s/%s" $service .) }}{{ end }}{{ end -}}
  {{- $filter := include "web.memberFilter" (dict "site" $.Values.memberSite "service" $service) -}}
  {{- $headers := dict "remove" (list "Set-Cookie") "set" (dict "Cache-Control" "private, no-store" "X-Content-Type-Options" "nosniff" "Referrer-Policy" "same-origin") -}}
  {{- $plugins := dict "serverless-pre-function" (dict "phase" "rewrite" "functions" (list $filter)) "response-rewrite" (dict "headers" $headers) -}}
  {{- if eq $service "ai" -}}
    {{- $routes := include "web.publicationRoutes" (dict "root" $ "listener" "portal" "port" $port "plugins" $plugins) | fromJsonArray -}}
    {{- $rules = concat $rules $routes -}}
  {{- end -}}
  {{- $timeout := dict -}}
  {{- if eq $service "project" }}{{ $timeout = dict "connect" 5 "send" 60 "read" 610 }}{{ end -}}
  {{- range $method := list "GET" "POST" -}}
    {{- $selected := list -}}
    {{- range $paths -}}
      {{- if eq (has . $get) (eq $method "GET") }}{{ $selected = append $selected . }}{{ end -}}
    {{- end -}}
    {{- $id := printf "member-%s" (trunc 25 (sha256sum (printf "%s/%s/%s" $.Release.Name $service $method))) -}}
    {{- $args := dict "root" $ "id" $id "tier" "shared" "service" $service "listener" "portal" "method" $method "paths" $selected "port" $port "plugins" $plugins "timeout" $timeout -}}
    {{- $rules = append $rules (include "web.siteRule" $args | fromJson) -}}
  {{- end -}}
{{- end -}}
{{- mustToJson $rules -}}
{{- end -}}
