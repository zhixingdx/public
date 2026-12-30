package config

import "time"

// DefaultAITimeout 是调用 shared-ai 及其上游模型的默认单次请求时限。
const DefaultAITimeout = 10 * time.Minute
