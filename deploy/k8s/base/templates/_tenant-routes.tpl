{{- define "base.tenantRoutes" -}}
{{- $root := .root -}}
{{- $g := $root.Values.gateway -}}
{{- $hosts := $g.tenantSiteHosts | default list -}}
{{- range $host := $hosts -}}
{{- range $group := list $g.platformSiteHosts $g.manageHosts $g.portalHosts $g.platformManageHosts $g.platformPortalHosts -}}
{{- if has $host ($group | default list) -}}{{ fail (printf "租户站点 %s 需要独立的入口域名" $host) }}{{- end -}}
{{- end -}}
{{- end -}}
{{- $rules := list -}}
{{- range $file, $_ := $root.Files.Glob "tenant-http/*.yaml" -}}
{{- $service := trimSuffix ".yaml" (base $file) -}}
{{- $item := index $.instances $service -}}
{{- $port := (index $.catalog $service).ports.portal -}}
{{- range $scope, $methods := $root.Files.Get $file | fromYaml -}}
{{- range $method, $paths := $methods -}}
{{- $id := printf "tenant-%s-%s-%s" $service $scope (lower $method) -}}
{{- $rule := dict "id" $id "enabled" false "resource" "routes" -}}
{{- if and $hosts $item.enabled (dig "routes" "portal" true $item) -}}
{{- $uris := list -}}
{{- range $paths -}}{{- $uris = append $uris (printf "/api/base/%s/portal/%s" $service .) -}}{{- end -}}
{{- $headers := list "host" "content-type" "content-length" "authorization" "x-tenant-validity" "user-agent" "x-md-global-client-id" "x-md-global-language" -}}
{{- if has $scope (list "staff" "scoped" "site") -}}{{- $headers = append $headers "x-md-global-tenantid" -}}{{- end -}}
{{- if eq $scope "websocket" -}}
{{- $headers = list "host" "connection" "upgrade" "origin" "sec-websocket-key" "sec-websocket-version" "sec-websocket-protocol" -}}
{{- end -}}
{{- $entries := list -}}
{{- range $headers -}}{{- $entries = append $entries (printf "[%q]=true" .) -}}{{- end -}}
{{- $realm := "'default'" -}}
{{- if eq $scope "scoped" -}}
{{- $realm = "headers['x-md-global-realm']" -}}
{{- else if or (has $scope (list "site" "staff")) (and (eq $scope "global") (eq $service "iam")) -}}
{{- $realm = printf "%q" ($g.tenantSiteRealm | default "default") -}}
{{- else if eq $scope "realm" -}}
{{- $realm = printf "(ngx.var.arg_name == 'default' and 'default' or %q)" ($g.tenantSiteRealm | default "default") -}}
{{- end -}}
{{- $filter := printf `return function()
  local headers, err = ngx.req.get_headers()
  if err then return ngx.exit(400) end
  local app = headers["x-md-global-app"]
  local keep = {%s}
  for name in pairs(headers) do
    if not keep[string.lower(name)] then ngx.req.clear_header(name) end
  end
  if app ~= "workspace-app" and app ~= "personal" and app ~= "console" then app = "workspace" end
  ngx.req.set_header("X-Md-Global-App", app)
  ngx.req.set_header("X-Md-Global-Realm", %s)
end` (join "," $entries) $realm -}}
{{- $node := dict "host" (printf "%s.%s.svc.%s" (include "base.name" $service) $root.Release.Namespace $root.Values.clusterDomain) "port" $port "weight" 1 -}}
{{- $plugins := dict "serverless-pre-function" (dict "phase" "rewrite" "functions" (list $filter)) -}}
{{- if has $service (list "iam" "user") -}}
{{- $_ := set $plugins "response-rewrite" (dict "headers" (dict "remove" (list "Set-Cookie"))) -}}
{{- end -}}
{{- $value := dict "hosts" $hosts "uris" $uris "methods" (list $method) "vars" (list (list "scheme" "==" "https")) "priority" 20 "plugins" $plugins "upstream" (dict "type" "roundrobin" "nodes" (list $node)) -}}
{{- if eq $scope "websocket" -}}{{- $_ := set $value "enable_websocket" true -}}{{- end -}}
{{- $_ := set $rule "value" $value -}}{{- $_ := set $rule "enabled" true -}}
{{- end -}}
{{- $rules = append $rules $rule -}}
{{- end -}}{{- end -}}{{- end -}}
{{- toJson $rules -}}
{{- end -}}
