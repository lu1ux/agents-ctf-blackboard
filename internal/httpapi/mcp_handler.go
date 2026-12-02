package httpapi

import (
	"net/http"

	"agents-ctf-blackboard/internal/mcp"
)

var mcpHandler http.Handler

// handleMCP delegates to the MCP Streamable HTTP handler. The principal was
// already resolved by authed(); the per-request tool server reads it from
// the request context.
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) error {
	if mcpHandler == nil {
		mcpHandler = mcp.Handler(s.svc, Principal, s.log)
	}
	mcpHandler.ServeHTTP(w, r)
	return nil
}
