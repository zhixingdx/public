{{/* 普通交易与订阅购买共用的下游。未随本 release 部署时，应显式指向已有服务。 */}}
{{- define "shared.tradeClients" -}}
{{- $config := .config -}}
{{- $overrides := (.services.trade.config | default dict).services | default dict -}}
{{- $extra := $config.extra | default dict -}}
{{- $clients := dict -}}
{{- if .commerce -}}
{{- if not (index $config.services "base-payment") -}}
{{- fail "shared-trade 依赖 base-payment，不可清空支付地址" -}}
{{- end -}}
{{- range $key := list "catalog" "fulfillment" -}}
{{- $name := printf "shared-%s" $key -}}
{{- $local := (index $.services $key | default dict).enabled -}}
{{- if or (not (index $config.services $name)) (and (not $local) (not (index $overrides $name))) -}}
{{- fail (printf "shared-trade 依赖 %s，请启用 services.%s 或配置 services.trade.config.services.%s" $name $key $name) -}}
{{- end -}}
{{- end -}}

{{/* 仅注入文件引用。显式配置整组保留，避免混合不同签发方的证书和私钥。 */}}
{{- $clients = dict
    "commerceTLS" (dict
        "certFile" "/run/service-secret/service.crt"
        "keyFile" "/run/service-secret/service.key"
        "caFile" "/run/service-secret/ca.crt"
        "serverNames" (dict "shared-catalog" "shared-catalog" "base-payment" "base-payment"))
    "fulfillmentTLS" (dict
        "certFile" "/run/service-secret/fulfillment-client.crt"
        "keyFile" "/run/service-secret/fulfillment-client.key"
        "caFile" "/run/service-secret/fulfillment-ca.crt"
        "serverNames" (dict "shared-fulfillment" "shared-fulfillment")) -}}
{{- end -}}
{{- $site := .services.trade.memberSite | default dict -}}
{{- $authority := index $overrides "base-audit-accounts" -}}
{{- if or (and $site.tenantID $site.realm) $authority $extra.accountTLS -}}
{{- if not (and (kindIs "string" $authority) (regexMatch "^[^[:space:]/@?#]+:[0-9]+$" $authority)) -}}
{{- fail "交易成员入口需要显式配置 services.trade.config.services.base-audit-accounts 指向已登记成员来源的双向认证审计入口" -}}
{{- end -}}
{{- if not (hasKey $extra "accountTLS") -}}
{{- $_ := set $extra "accountTLS" (dict "certFile" "/run/service-secret/account-client.crt" "keyFile" "/run/service-secret/account-client.key" "caFile" "/run/service-secret/account-ca.crt" "serverNames" (dict "base-audit" "base-audit")) -}}
{{- end -}}
{{- $_ := set $clients "accountTLS" $extra.accountTLS -}}
{{- end -}}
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

{{/* 账号代次必须显式指向强验证入口，不能从普通审计地址推断。 */}}
{{- define "shared.checkoutClients" -}}
{{- $raw := (index .services .key).config | default dict -}}
{{- $data := $raw.data | default dict -}}
{{- $extra := $raw.extra | default dict -}}
{{- $services := $raw.services | default dict -}}
{{- $isPromo := eq .key "promotion" -}}
{{- $other := omit $extra "disabledWrites" -}}
{{- if $isPromo -}}
{{- if not (kindIs "bool" $extra.enableSales) }}{{ fail "营销 enableSales 须为布尔值" }}{{ end -}}
{{- $other = omit $other "enableSales" -}}
{{- end -}}
{{- if or (omit $raw "data" "extra" "services") (omit $data "noCreateSchema") $other (omit $services "shared-catalog" "shared-member" "base-audit" "base-audit-accounts" "base-tenant") -}}
{{- fail (printf "services.%s.config 只支持后端地址、data.noCreateSchema 和业务开关，凭据请使用运行时 Secret" .key) -}}
{{- end -}}
{{- if not (and (kindIs "bool" $data.noCreateSchema) (kindIs "bool" $extra.disabledWrites)) -}}
{{- fail "noCreateSchema 和 disabledWrites 须为布尔值" -}}
{{- end -}}
{{- if not (and (kindIs "string" (index $services "base-audit-accounts")) (regexMatch "^[^[:space:]/@?#]+:[0-9]+$" (index $services "base-audit-accounts"))) -}}
{{- fail (printf "请显式配置 services.%s.config.services.base-audit-accounts，指向已登记账号来源的 mTLS 审计入口" .key) -}}
{{- end -}}
{{- if and (not (.services.catalog | default dict).enabled) (not (index $services "shared-catalog")) -}}
{{- fail (printf "请启用 services.catalog 或指定 services.%s.config.services.shared-catalog" .key) -}}
{{- end -}}
{{- range $name, $peer := dict "catalog" "shared-catalog" "account" "base-audit" -}}
{{- $prefix := printf "/run/service-secret/%s" $name -}}
{{- $field := ternary "commerce" $name (and $isPromo (eq $name "catalog")) -}}
{{- $_ := set $.config.extra (printf "%sTLS" $field) (dict "certFile" (printf "%s-client.crt" $prefix) "keyFile" (printf "%s-client.key" $prefix) "caFile" (printf "%s-ca.crt" $prefix) "serverNames" (dict $peer $peer)) -}}
{{- end -}}
{{- end -}}
