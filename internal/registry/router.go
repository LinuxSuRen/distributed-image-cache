package registry

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Route binds one upstream Registry client to the blob source used before the
// upstream fallback. Name is used to keep manifest cache entries from
// colliding when two registries use the same repository and reference.
type Route struct {
	Name   string
	Client *Client
	Source BlobSource
}

// Resolver selects a configured route from the request authority. The
// X-Registry-Host header is intended for a trusted reverse proxy that keeps
// the original Registry host while forwarding to this service. A direct
// request can select a route by using a cache DNS alias as its Host header.
type Resolver struct {
	fallback Route
	routes   map[string]Route
}

func NewResolver(fallback Route, routes map[string]Route) (*Resolver, error) {
	if fallback.Client == nil || fallback.Source == nil {
		return nil, errors.New("fallback registry route is incomplete")
	}
	if fallback.Name == "" {
		fallback.Name = "default"
	}
	resolver := &Resolver{fallback: fallback, routes: make(map[string]Route, len(routes))}
	for authority, route := range routes {
		key, err := normalizeAuthority(authority)
		if err != nil {
			return nil, err
		}
		if route.Client == nil || route.Source == nil {
			return nil, fmt.Errorf("registry route %q is incomplete", authority)
		}
		if route.Name == "" {
			route.Name = key
		}
		resolver.routes[key] = route
	}
	return resolver, nil
}

func (r *Resolver) Resolve(request *http.Request) Route {
	if r == nil {
		return Route{}
	}
	for _, candidate := range []string{request.Header.Get("X-Registry-Host"), request.Host} {
		for _, key := range authorityCandidates(candidate) {
			if route, ok := r.routes[key]; ok {
				return route
			}
		}
	}
	return r.fallback
}

func normalizeAuthority(value string) (string, error) {
	value = strings.TrimSpace(strings.ToLower(value))
	if value == "" {
		return "", errors.New("registry route domain is required")
	}
	if strings.Contains(value, "/") || strings.ContainsAny(value, "?#") {
		return "", fmt.Errorf("registry route domain %q must be a host name", value)
	}
	if strings.Contains(value, "://") {
		return "", fmt.Errorf("registry route domain %q must not include a scheme", value)
	}
	if host, port, err := net.SplitHostPort(value); err == nil {
		if host == "" || port == "" {
			return "", fmt.Errorf("registry route domain %q is invalid", value)
		}
		return net.JoinHostPort(strings.TrimSuffix(host, "."), port), nil
	}
	if strings.Contains(value, ":") && net.ParseIP(value) == nil {
		return "", fmt.Errorf("registry route domain %q is invalid", value)
	}
	return strings.TrimSuffix(value, "."), nil
}

func authorityCandidates(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
		value = parsed.Host
	}
	value = strings.ToLower(strings.TrimSuffix(value, "."))
	result := []string{}
	if authority, err := normalizeAuthority(value); err == nil {
		result = append(result, authority)
		if host, _, err := net.SplitHostPort(authority); err == nil {
			result = append(result, strings.TrimSuffix(host, "."))
		}
	}
	return result
}
