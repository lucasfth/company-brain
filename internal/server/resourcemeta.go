package server

// Resource metadata for the MCP authorization spec (2025-06-18): serves
// /.well-known/oauth-protected-resource pointing at this server's own public
// base URL, and builds the resource_metadata WWW-Authenticate challenge.
//
// The issuer (when configured) is listed as an authorization server.
// Without a public base URL the route returns 404 and MCP clients keep
// relying on the cb_ token flow.

import (
	"encoding/json"
	"net/http"
	"strings"
)

// ResourceMetadata is the JSON shape from the MCP authorization spec
// (protected resource metadata, RFC 8707 resource indicators).
type ResourceMetadata struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers,omitempty"`
}

// resourceMetaHandler serves GET /.well-known/oauth-protected-resource.
func resourceMetaHandler(baseURL, issuer string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		meta := ResourceMetadata{Resource: strings.TrimRight(baseURL, "/") + "/"}
		if issuer != "" {
			meta.AuthorizationServers = []string{strings.TrimRight(issuer, "/")}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_ = json.NewEncoder(w).Encode(meta)
	})
}

// resourceMetadataChallenge returns the WWW-Authenticate value for a 401 on
// an MCP endpoint, including the resource_metadata hint required by the MCP
// authorization spec so clients can discover the issuer from the public URL.
func resourceMetadataChallenge(baseURL, issuer string) string {
	return "Bearer resource_metadata=\"" + strings.TrimRight(baseURL, "/") + "/.well-known/oauth-protected-resource\""
}
