{{- define "base.platformRoutes" -}}
{{- $g := .root.Values.gateway -}}
{{- $hosts := $g.platformSiteHosts | default list -}}
{{- range $host := $hosts -}}
{{- range $group := list $g.manageHosts $g.portalHosts $g.platformManageHosts $g.platformPortalHosts -}}
{{- if has $host $group -}}{{ fail (printf "平台站点 %s 不能同时绑定通配 API 入口" $host) }}{{- end -}}
{{- end -}}
{{- end -}}
{{- $rules := list -}}
{{- $routes := .root.Files.Get "platform-http.yaml" | fromYaml -}}
{{- range $key, $roles := $routes -}}
{{- $item := index $.instances $key -}}
{{- $service := include "base.name" $key -}}
{{- range $group, $methods := $roles -}}
{{- $role := first (splitList "-" $group) -}}
{{- $port := index (index $.catalog $key).ports $role -}}
{{- $prefix := printf "/api/base/%s/%s/" $key $role -}}
{{- if eq $key "platform-iam" -}}{{- $prefix = printf "/api/platform/base/iam/%s/" $role -}}{{- end -}}
{{- range $method, $paths := $methods -}}
{{- $id := printf "site-%s-%s-%s" $key (trimPrefix "manage-" $group) (lower $method) -}}
{{- $rule := dict "id" $id "enabled" false "resource" "routes" -}}
{{- if and $hosts $item.enabled (dig "routes" $role true $item) -}}
{{- $uris := list -}}
{{- range $paths -}}{{- $uris = append $uris (printf "%s%s" $prefix .) -}}{{- end -}}
{{- $forwardTenant := and (eq $role "portal") (has $key (list "iam" "tenant")) -}}
{{- $forwardRealm := and (eq $key "dataset") (has $group (list "manage-dictionary" "portal")) -}}
{{- $keep := list "host" "content-type" "content-length" "authorization" "user-agent" "accept" "accept-language" "x-md-global-client-id" "x-md-global-language" -}}
{{- if $forwardTenant -}}{{- $keep = append $keep "x-md-global-tenantid" -}}{{- end -}}
{{- if $forwardRealm -}}{{- $keep = append $keep "x-md-global-realm" -}}{{- end -}}
{{- $entries := list -}}
{{- range $keep -}}{{- $entries = append $entries (printf "[%q]=true" .) -}}{{- end -}}
{{- $filter := printf "return function() local keep={%s}; local headers,err=ngx.req.get_headers(); if err then return ngx.exit(400) end; for name in pairs(headers) do if not keep[string.lower(name)] then ngx.req.clear_header(name) end end end" (join "," $entries) -}}
{{- $set := dict "X-Md-Global-App" "platform" -}}
{{- if and (not $forwardTenant) (ne $key "user") (not (and (eq $key "dataset") (eq $role "portal"))) -}}
{{- $_ := set $set "X-Md-Global-Tenantid" "1000" -}}
{{- end -}}
{{- $rewrite := dict "headers" (dict "set" $set) -}}
{{- if eq $key "platform-iam" -}}{{- $_ := set $rewrite "regex_uri" (list "^/api/platform/base/iam/(.*)$" "/api/base/iam/$1") -}}{{- end -}}
{{- $node := dict "host" (printf "%s.%s.svc.%s" $service $.root.Release.Namespace $.root.Values.clusterDomain) "port" $port "weight" 1 -}}
{{- $plugins := dict "serverless-pre-function" (dict "phase" "rewrite" "functions" (list $filter)) "proxy-rewrite" $rewrite -}}
{{- $value := dict "hosts" $hosts "uris" $uris "methods" (list $method) "vars" (list (list "scheme" "==" "https")) "priority" 20 "plugins" $plugins "upstream" (dict "type" "roundrobin" "nodes" (list $node)) -}}
{{- $_ := set $rule "value" $value -}}{{- $_ := set $rule "enabled" true -}}
{{- end -}}
{{- $rules = append $rules $rule -}}
{{- end -}}{{- end -}}{{- end -}}
{{- toJson $rules -}}
{{- end -}}
