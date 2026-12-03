package mcpclient

import "net/netip"

// AllowAll accepts every address. For tests only: the client's default
// refuses every address, and the server passes its own list
// (server.CheckMCPAddr).
func AllowAll(netip.Addr) error { return nil }
