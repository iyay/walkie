package chatgroups

import "walkie/internal/daemonapi"

// CreationBlocked reads the guard's answer to a status request: whether creation is blocked,
// and until when as the daemon wrote it. group-create status and doctor both read it here.
func CreationBlocked(resp daemonapi.Response) (bool, string) {
	return resp.Status != "", resp.Status
}
