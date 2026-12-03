package server

import (
	"context"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// organizationAuditSink is where an install token's audit rows go.
// *sqlc.Queries is one.
type organizationAuditSink interface {
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
}

// InstallTokenAuditWriter is the InstallTokenAuditor that writes an install
// token's create and revoke to organization_audit_events under the reserved
// install organization (db.InstallOrganizationID), as kind token with the
// subject `name (role)`, the same as an organization token's rows (IMM-2839,
// decision 6 of IMM-2836). Never the permission set.
type InstallTokenAuditWriter struct {
	sink organizationAuditSink
}

// NewInstallTokenAuditWriter returns the writer over sink.
func NewInstallTokenAuditWriter(sink organizationAuditSink) *InstallTokenAuditWriter {
	return &InstallTokenAuditWriter{sink: sink}
}

var _ InstallTokenAuditor = (*InstallTokenAuditWriter)(nil)

// RecordInstallToken writes one audit row for e.
func (w *InstallTokenAuditWriter) RecordInstallToken(ctx context.Context, e InstallTokenAuditEvent) error {
	org, err := parseUUID(db.InstallOrganizationID)
	if err != nil {
		return err
	}
	id, err := newUUID()
	if err != nil {
		return err
	}
	subject := tokenAuditSubject(e.Name, e.Role)
	if e.Action == "rotate" && e.NewName != "" {
		subject = tokenRotateAuditSubject(e.Name, e.Role, e.NewName)
	}
	return w.sink.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: org, Actor: e.Actor,
		Kind: tokenAuditKind, Action: e.Action, Subject: subject})
}
