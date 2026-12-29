package config

// EffectiveExpirationSeconds 返回缓存有效期上限（秒）。只在缺省时使用一天，保留显式非正数供启动校验。
func (c *Cache) EffectiveExpirationSeconds() int32 {
	if c == nil || c.ExpirationSeconds == nil {
		return 86400
	}
	return c.GetExpirationSeconds()
}
