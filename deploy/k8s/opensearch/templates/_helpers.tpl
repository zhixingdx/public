{{- define "opensearch.image" -}}
{{- $lines := splitList "\n" (.root.Files.Get "images.lock" | trim) -}}
{{- $fields := regexSplit "\\s+" (index $lines .line) -1 -}}
{{- printf "%s@%s" (index $fields 1) (index $fields 2) -}}
{{- end -}}
