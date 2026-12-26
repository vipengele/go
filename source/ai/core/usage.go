package ai

// Usage counts the tokens of one response. CacheRead and CacheWrite are the input tokens read from and
// written to the provider's cache, for every provider that caches.
type Usage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
}
