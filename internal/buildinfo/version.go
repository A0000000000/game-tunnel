// Package buildinfo holds version information shared by the client and server.
package buildinfo

// Version is the overall game-tunnel client/server version. Bump it when
// changing the client/server contract or user-visible behavior.
const Version = "0.4.0"

// DefaultClientVersion is the version assumed for clients that predate the
// versioned configuration request and therefore send no version.
const DefaultClientVersion = "0.1.0"
