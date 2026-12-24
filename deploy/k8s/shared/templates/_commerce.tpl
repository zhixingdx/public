{{/* 普通交易与订阅购买共用的下游。未随本 release 部署时，应显式指向已有服务。 */}}
{{- define "shared.tradeClients" -}}
{{- $config := .config -}}
{{- $overrides := (.services.trade.config | default dict).services | default dict -}}
{{- range $key := list "catalog" "payment" "fulfillment" -}}
{{- $name := printf "shared-%s" $key -}}
{{- $local := (index $.services $key | default dict).enabled -}}
{{- if or (not (index $config.services $name)) (and (not $local) (not (index $overrides $name))) -}}
{{- fail (printf "shared-trade 依赖 %s，请启用 services.%s 或配置 services.trade.config.services.%s" $name $key $name) -}}
{{- end -}}
{{- end -}}

{{/* 仅注入文件引用。显式配置整组保留，避免混合不同签发方的证书和私钥。 */}}
{{- $extra := $config.extra | default dict -}}
{{- $clients := dict
    "commerceTLS" (dict
        "certFile" "/run/service-secret/service.crt"
        "keyFile" "/run/service-secret/service.key"
        "caFile" "/run/service-secret/ca.crt"
        "serverNames" (dict "shared-catalog" "shared-catalog" "shared-payment" "shared-payment"))
    "fulfillmentTLS" (dict
        "certFile" "/run/service-secret/fulfillment-client.crt"
        "keyFile" "/run/service-secret/fulfillment-client.key"
        "caFile" "/run/service-secret/fulfillment-ca.crt"
        "serverNames" (dict "shared-fulfillment" "shared-fulfillment")) -}}
{{- range $key, $defaults := $clients -}}
{{- $tls := $config.grpcClientTLS -}}
{{- if hasKey $extra $key -}}
{{- $tls = get $extra $key -}}
{{- else if not $tls -}}
{{- $tls = $defaults -}}
{{- $_ := set $extra $key $defaults -}}
{{- end -}}
{{- range $field := list "certFile" "keyFile" "caFile" -}}
{{- if or (not (kindIs "map" $tls)) (not (kindIs "string" (get $tls $field))) (not (trim (get $tls $field))) -}}
{{- fail (printf "shared-trade 的 %s 缺少 %s 文件路径" $key $field) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $_ := set $config "extra" $extra -}}
{{- end -}}
