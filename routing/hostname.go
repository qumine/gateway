package routing

// Gateway API hostnames are exact names or "*." wildcards, which match any
// hostname with that suffix and at least one more label ("*.example.com"
// matches "a.example.com" and "a.b.example.com", not "example.com").

import "strings"

func isWildcard(h string) bool { return strings.HasPrefix(h, "*.") }

func wildcardSuffix(h string) string { return strings.TrimPrefix(h, "*.") }

// hostnameMatches reports whether a concrete host matches an exact or
// wildcard pattern.
func hostnameMatches(pattern, host string) bool {
	if !isWildcard(pattern) {
		return pattern == host
	}
	suffix := pattern[1:] // ".example.com"
	return len(host) > len(suffix) && strings.HasSuffix(host, suffix) && !strings.HasPrefix(host, ".")
}

// intersectHostnames returns the hostnames both a listener hostname and a
// route hostname match, as one hostname, or false when there is none. An
// empty listener hostname matches everything.
func intersectHostnames(listener, route string) (string, bool) {
	switch {
	case listener == "" || listener == route:
		return route, true
	case !isWildcard(route):
		if hostnameMatches(listener, route) {
			return route, true
		}
	case !isWildcard(listener):
		if hostnameMatches(route, listener) {
			return listener, true
		}
	// Two wildcards: the more specific one, if it lies within the other.
	case hostnameMatches(listener, wildcardSuffix(route)):
		return route, true
	case hostnameMatches(route, wildcardSuffix(listener)):
		return listener, true
	}
	return "", false
}

// hostnameSpecificity orders listener hostnames for matching: exact hostnames
// first, then wildcards with longer suffixes, then no hostname.
func hostnameSpecificity(h string) int {
	switch {
	case h == "":
		return 0
	case isWildcard(h):
		return 1 + len(h)
	}
	return 1 << 20
}

func normalizeHostname(h string) string {
	return strings.ToLower(strings.TrimSuffix(h, "."))
}
