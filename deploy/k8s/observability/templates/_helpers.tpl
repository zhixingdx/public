{{- define "observability.routeHost" -}}
{{- $g := .Values.gateway -}}
{{- $host := $g.host -}}
{{- $name := printf "%s-access" .Release.Name -}}
{{- $access := lookup "v1" "ConfigMap" .Release.Namespace $name -}}
{{- if $access -}}
{{- $host = required (printf "请在 ConfigMap %s/%s 填写 data.host" .Release.Namespace $name) (dig "data" "host" "" $access) -}}
{{- else if not $host -}}
{{- $rulesName := default "gateway-rules" $g.rulesConfigMap -}}
{{- $cm := lookup "v1" "ConfigMap" $g.namespace $rulesName | default dict -}}
{{- $config := dig "data" "rules.json" "{}" $cm | fromJson -}}
{{- $hosts := list -}}
{{- range $rule := $config.rules -}}
  {{- if and $rule.enabled (eq $rule.template "gateway-admin") -}}
    {{- range $host := dig "parameters" "hosts" (list) $rule -}}
      {{- if hasPrefix "gateway." $host -}}
        {{- $hosts = append $hosts (printf "observe.%s" (trimPrefix "gateway." $host)) -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- $hosts = uniq $hosts -}}
{{- if ne (len $hosts) 1 -}}
{{- fail (printf "无法从 %s/%s 确定唯一观测域名（候选：%s）。请使用 --set-string gateway.host=<观测域名>。" $g.namespace $rulesName (join ", " $hosts)) -}}
{{- end -}}
{{- $host = first $hosts -}}
{{- end -}}
{{- $label := "[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?" -}}
{{- if or (gt (len $host) 253) (not (regexMatch (printf "^%s([.]%s)*$" $label $label) $host)) -}}
{{- fail "观测入口必须是具体的 DNS 主机名，请检查访问配置的 data.host 或初始化参数 gateway.host" -}}
{{- end -}}
{{- lower $host -}}
{{- end -}}
