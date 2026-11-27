package config

import (
	"fmt"
	"strings"
)

func (c Config) validateEndpointCache(
	ep EndpointConfig,
	prefix string,
) error {
	if ep.Cache == nil {
		return nil
	}

	cache := ep.Cache

	if strings.TrimSpace(cache.Datastore) == "" ||
		cache.Datastore != strings.TrimSpace(cache.Datastore) {
		return fmt.Errorf(
			"%s.datastore must be non-empty canonical text",
			prefix,
		)
	}

	if strings.TrimSpace(cache.Origin) == "" ||
		cache.Origin != strings.TrimSpace(cache.Origin) {
		return fmt.Errorf(
			"%s.origin must be non-empty canonical text",
			prefix,
		)
	}

	ds, ok := c.Datastores[cache.Datastore]
	if !ok {
		return fmt.Errorf(
			"%s.datastore %q is not configured",
			prefix,
			cache.Datastore,
		)
	}

	if ds.Kind != "redis" {
		return fmt.Errorf(
			"%s.datastore %q kind=%q, want redis",
			prefix,
			cache.Datastore,
			ds.Kind,
		)
	}

	gets := 0

	for _, op := range ep.Datastore {
		if op.Ref == cache.Datastore &&
			op.Op == "get" {
			gets++
		}
	}

	if gets != 1 {
		return fmt.Errorf(
			"%s.datastore %q Redis GET count=%d, want 1",
			prefix,
			cache.Datastore,
			gets,
		)
	}

	origins := 0

	for _, call := range ep.Calls {
		if call.Kind == "sync" &&
			call.Target == cache.Origin {
			origins++
		}
	}

	if origins != 1 {
		return fmt.Errorf(
			"%s.origin %q sync call count=%d, want 1",
			prefix,
			cache.Origin,
			origins,
		)
	}

	return nil
}
