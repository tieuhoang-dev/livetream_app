package shipping

import "sync"

// OverrideProvider is an injection point for isolated tests. Production uses
// the GHN quote-only client built from backend environment configuration.
var OverrideProvider Provider

var providerCache struct {
	sync.Mutex
	cfg    Config
	client Provider
}

func Default() (Provider, error) {
	if OverrideProvider != nil {
		return OverrideProvider, nil
	}
	cfg, err := ConfigFromEnv()
	if err != nil {
		return nil, err
	}
	providerCache.Lock()
	defer providerCache.Unlock()
	if providerCache.client == nil || providerCache.cfg != cfg {
		client, err := New(cfg)
		if err != nil {
			return nil, err
		}
		providerCache.cfg, providerCache.client = cfg, client
	}
	return providerCache.client, nil
}
