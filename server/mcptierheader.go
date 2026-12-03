package server

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/secretbox"
)

// Sealed header credentials of the organization and install tiers (IMM-2744,
// plan item 4d of docs/personal-organization.md, epic IMM-2724).
//
// A project's header server sends one of the project's secrets. An
// organization or install server has no project, so its value is a row of
// mcp_server_header_secrets: sealed with secretbox under the credentials key,
// the server's id as additional data, so a ciphertext moved to another server
// does not open. The tier's routes write it (header_value on a create or a
// patch, which needs that tier's Patch or Create permission) and nothing
// returns it: the server shows only header_value_set. The MCP proxy opens it
// per call (MCPTierHeaderSecrets), never at launch, so a pod never holds it.
// It is dropped with the server, when the server leaves auth kind header, and
// when its url changes (a credential is never sent to an address its owner did
// not register it for).

const mcpTierHeaderAADVersion = "huddle:mcp-tier-header:v1:"

// mcpTierHeaderAAD binds a ciphertext to its server.
func mcpTierHeaderAAD(server pgtype.UUID) []byte {
	b := make([]byte, 0, len(mcpTierHeaderAADVersion)+16)
	b = append(b, mcpTierHeaderAADVersion...)
	return append(b, server.Bytes[:]...)
}

// sealMCPTierHeader seals value for server.
func sealMCPTierHeader(box *secretbox.Box, server pgtype.UUID, value string) ([]byte, error) {
	if box == nil {
		return nil, errors.New("MCP header credentials: this server has no credentials key")
	}
	return box.Seal([]byte(value), mcpTierHeaderAAD(server))
}

// validateMCPHeaderValue reports why value may not be a header's value, or
// nil. The message never quotes it.
func validateMCPHeaderValue(value string) error {
	switch {
	case value == "":
		return errMCPRule("header_value is empty")
	case len(value) > maxSecretValue:
		return errMCPRule(fmt.Sprintf("header_value is longer than %d bytes", maxSecretValue))
	case !utf8.ValidString(value):
		return errMCPRule("header_value is not valid UTF-8")
	}
	if !validMCPHeaderValue(value) {
		return errMCPRule("header_value holds a control character, which a header value cannot")
	}
	return nil
}

// mcpTierHeaderQueries is the part of sqlc.Queries the proxy reads.
type mcpTierHeaderQueries interface {
	GetMCPServerHeaderSecret(ctx context.Context, serverID pgtype.UUID) ([]byte, error)
}

// MCPTierHeaderSecrets opens an organization or install server's header
// credential, for MCPStore.
type MCPTierHeaderSecrets struct {
	q   mcpTierHeaderQueries
	box *secretbox.Box
}

// NewMCPTierHeaderSecrets returns the opener. A nil box opens nothing.
func NewMCPTierHeaderSecrets(q mcpTierHeaderQueries, box *secretbox.Box) *MCPTierHeaderSecrets {
	return &MCPTierHeaderSecrets{q: q, box: box}
}

// Open returns the server's value, and false when it has none. Like
// OpenSecret it logs nothing and opens only the row asked for.
func (s *MCPTierHeaderSecrets) Open(ctx context.Context, server pgtype.UUID) (string, bool, error) {
	if s == nil || s.q == nil {
		return "", false, nil
	}
	ct, err := s.q.GetMCPServerHeaderSecret(ctx, server)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	} else if err != nil {
		return "", false, err
	}
	if s.box == nil {
		return "", false, errors.New("MCP header credentials: this server has no credentials key")
	}
	plain, err := s.box.Open(ct, mcpTierHeaderAAD(server))
	if err != nil {
		return "", false, errors.New("MCP header credentials: the stored value does not open")
	}
	return string(plain), true, nil
}

var _ mcpTierHeaderQueries = (*sqlc.Queries)(nil)
