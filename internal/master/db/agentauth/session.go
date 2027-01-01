// Package agentauth coordinates the Master HTTP and WebSocket credential paths.
package agentauth

import (
	"hash/maphash"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// TakeToken removes credentials before authentication, upgrade or error handling.
// The legacy query form is for rolling upgrades only. A malformed, duplicate or
// rejected Authorization header must never downgrade to a query credential.
func TakeToken(r *http.Request) string {
	auth := r.Header.Values("Authorization")
	r.Header.Del("Authorization")
	raw := r.URL.RawQuery
	r.URL.RawQuery = ""
	r.URL.ForceQuery = false
	r.RequestURI = r.URL.RequestURI()

	if len(auth) != 0 {
		if len(auth) != 1 {
			return ""
		}
		scheme, token, ok := strings.Cut(auth[0], " ")
		token = strings.TrimLeft(token, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || strings.ContainsAny(token, " \t\r\n,") {
			return ""
		}
		return token
	}
	query, err := url.ParseQuery(raw)
	if err != nil || len(query["token"]) != 1 {
		return ""
	}
	return query.Get("token")
}

// Serialize the final credential check + hub registration with revocation +
// disconnect. Bounded stripes avoid keeping locks for arbitrary request IDs.
var sessionLocks [64]sync.Mutex
var seed = maphash.MakeSeed()

func LockSession(agentID string) func() {
	mu := &sessionLocks[maphash.String(seed, agentID)%uint64(len(sessionLocks))]
	mu.Lock()
	return mu.Unlock
}
