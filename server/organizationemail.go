package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/mail"
	"github.com/andrewmyhre/huddle/secretbox"
)

// An organization's email backend (IMM-2753, epic IMM-2752): where the mail
// its agents send leaves from. One backend per organization, either AWS SES
// (region, access key id, secret access key) or SMTP (host, port, TLS mode,
// optional username and password), plus the sender address and, for an
// organization that controls a domain, the domain and the local-part
// template a project's mail may use (mail.Identity).
//
// Reading needs OrganizationIntegrations: Read and changing it, or sending the
// test message, OrganizationIntegrations: Patch (IMM-3005, before it OrganizationEmail): an Organization Admin or Owner. Neither
// project token role holds either.
//
// The two secrets are write-only. They are sealed with the credentials key
// (secretbox), bound to the organization and the column, opened only to build
// a mail.Sender, and never in an answer, an audit row, a log line or an error
// text: the answers carry has_secret and has_password. A PUT that leaves a
// secret out keeps the stored one, but only while nothing it is sent to has
// changed (the SES access key id; the SMTP host, port and username): a new
// destination needs the secret typed again, or an administrator could point
// the stored password at a server of their own.
//
// An SMTP host must be a public one, as an MCP server's url must (mcpurl.go):
// the API dials it itself, so it is not a way to reach the cluster or the
// LAN. The check runs when the backend is saved and again, on the address
// actually dialled, when a message is sent. SES is only ever called at AWS's
// own regional endpoint.
//
// Each save writes an organization_audit_events row (kind email, action set,
// the backend kind as subject). The test send is logged, not audited, and goes
// to the caller's own address only.

const (
	// maxEmailSecret bounds a sealed credential.
	maxEmailSecret = 512
	// emailSendTimeout bounds the test send.
	emailSendTimeout = 30 * time.Second
	// A test send is rate limited per organization: emailTestMax in
	// emailTestWindow. Each one makes the API connect to an administrator's
	// SMTP host, so unlimited tests would be a way to probe.
	emailTestMax    = 5
	emailTestWindow = 10 * time.Minute
)

var (
	sesAccessKeyID = regexp.MustCompile(`^[A-Za-z0-9]{16,128}$`)
	smtpHostName   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

// The stored backend (IMM-3006). It is the organization's organization_integrations
// row of kind email: the public settings are the row's config document, and the
// SES secret access key or the SMTP password is the row's one sealed secrets
// box, bound to the row id by integrationAAD like any other integration's.
const (
	emailConfigSecretSES  = "ses_secret_access_key"
	emailConfigSecretSMTP = "smtp_password"
)

// emailConfigDoc is the config document of the row. Its JSON names are the
// properties of integrations/email's org schema.
type emailConfigDoc struct {
	Kind            string `json:"kind"`
	SenderAddress   string `json:"sender_address"`
	SenderDomain    string `json:"sender_domain,omitempty"`
	AddressTemplate string `json:"address_template,omitempty"`
	SESRegion       string `json:"ses_region,omitempty"`
	SESAccessKeyID  string `json:"ses_access_key_id,omitempty"`
	SMTPHost        string `json:"smtp_host,omitempty"`
	SMTPPort        int    `json:"smtp_port,omitempty"`
	SMTPTLS         string `json:"smtp_tls,omitempty"`
	SMTPUsername    string `json:"smtp_username,omitempty"`
}

// emailBackend is a stored backend with its secrets opened. It never leaves
// the package: an answer takes has_secret and has_password from it.
type emailBackend struct {
	emailConfigDoc
	ID           pgtype.UUID
	Enabled      bool
	SESSecret    string
	SMTPPassword string
	UpdatedBy    string
	UpdatedAt    time.Time
}

// errUnreadableSecrets marks a row whose config decoded but whose sealed
// secrets did not open (a lost or changed credentials key, or corrupt
// ciphertext). The emailBackend returned with it carries the config and no
// secrets, so a read can show it and a save can replace it.
var errUnreadableSecrets = errors.New("the stored email secrets cannot be opened")

// decodeEmail reads an organization_integrations row of kind email. When only
// the secrets are unreadable it returns the backend without them and an error
// wrapping errUnreadableSecrets.
func (a *OrganizationEmailAPI) decodeEmail(r sqlc.OrganizationIntegration) (emailBackend, error) {
	b := emailBackend{ID: r.ID, Enabled: r.Enabled, UpdatedBy: r.UpdatedBy, UpdatedAt: r.UpdatedAt.Time}
	if err := json.Unmarshal(r.Config, &b.emailConfigDoc); err != nil {
		return b, fmt.Errorf("read the email config: %w", err)
	}
	if len(r.SecretsCiphertext) > 0 {
		m, err := openMap(a.box, integrationAAD(r.ID, integrationColSecrets), r.SecretsCiphertext)
		if err != nil {
			return b, fmt.Errorf("%w: %v", errUnreadableSecrets, err)
		}
		b.SESSecret, b.SMTPPassword = m[emailConfigSecretSES], m[emailConfigSecretSMTP]
	}
	return b, nil
}

// secretsMap is the secrets the row stores, with no empty value.
func (b emailBackend) secretsMap() map[string]string {
	m := map[string]string{}
	if b.SESSecret != "" {
		m[emailConfigSecretSES] = b.SESSecret
	}
	if b.SMTPPassword != "" {
		m[emailConfigSecretSMTP] = b.SMTPPassword
	}
	return m
}

type organizationEmailStore interface {
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(organizationEmailTx) error) error
}

type organizationEmailTx interface {
	LockOrganizationForEmail(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	UpsertOrganizationIntegration(ctx context.Context, arg sqlc.UpsertOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
}

type pgOrganizationEmailStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgOrganizationEmailStore) inTx(ctx context.Context, fn func(organizationEmailTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// OrganizationEmailSES is the SES half of an answer: the secret is never in
// it.
type OrganizationEmailSES struct {
	Region      string `json:"region"`
	AccessKeyID string `json:"access_key_id"`
	HasSecret   bool   `json:"has_secret" doc:"Whether a secret access key is stored. It is never returned."`
}

// OrganizationEmailSMTP is the SMTP half of an answer.
type OrganizationEmailSMTP struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	TLS         string `json:"tls" enum:"starttls,implicit"`
	Username    string `json:"username,omitempty"`
	HasPassword bool   `json:"has_password" doc:"Whether a password is stored. It is never returned."`
}

// OrganizationEmailSettings is an organization's email backend as read.
type OrganizationEmailSettings struct {
	Configured      bool                   `json:"configured" doc:"False while the organization has no backend; every other field is then empty."`
	Kind            string                 `json:"kind,omitempty" enum:"ses,smtp"`
	Enabled         bool                   `json:"enabled"`
	SenderAddress   string                 `json:"sender_address,omitempty"`
	SenderDomain    string                 `json:"sender_domain,omitempty"`
	AddressTemplate string                 `json:"address_template,omitempty"`
	SES             *OrganizationEmailSES  `json:"ses,omitempty"`
	SMTP            *OrganizationEmailSMTP `json:"smtp,omitempty"`
	UpdatedBy       string                 `json:"updated_by,omitempty"`
	UpdatedAt       *time.Time             `json:"updated_at,omitempty"`
}

// OrganizationEmailOutput is the answer of GET and PUT.
type OrganizationEmailOutput struct {
	Body OrganizationEmailSettings
}

// OrganizationEmailInput names an organization's email backend.
type OrganizationEmailInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// OrganizationEmailSESInput is the SES half of a PUT.
type OrganizationEmailSESInput struct {
	Region          string `json:"region" doc:"An AWS region, such as us-east-1."`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key,omitempty" doc:"Write-only. Left out, the stored one is kept, but only while access_key_id is the one it was stored with."`
}

// OrganizationEmailSMTPInput is the SMTP half of a PUT.
type OrganizationEmailSMTPInput struct {
	Host     string `json:"host" doc:"A public DNS name or address. Loopback, private, link-local and cluster addresses are refused."`
	Port     int    `json:"port" minimum:"1" maximum:"65535"`
	TLS      string `json:"tls" enum:"starttls,implicit" doc:"starttls: connect in plaintext and upgrade (usually port 587). implicit: TLS from the first byte (usually port 465). There is no plaintext mode."`
	Username string `json:"username,omitempty" doc:"Empty for a relay that needs no login; the password must then be empty too."`
	Password string `json:"password,omitempty" doc:"Write-only. Left out, the stored one is kept, but only while host, port and username are the ones it was stored with."`
}

// SetOrganizationEmailInput is the request of PUT .../email.
type SetOrganizationEmailInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  struct {
		Kind            string                      `json:"kind" enum:"ses,smtp"`
		Enabled         *bool                       `json:"enabled,omitempty" doc:"Default true. A disabled backend is kept and sends nothing."`
		SenderAddress   string                      `json:"sender_address" doc:"The From address, such as agents@acme.example."`
		SenderDomain    string                      `json:"sender_domain,omitempty" doc:"A domain the organization controls, so a project's mail can come from a project address at it."`
		AddressTemplate string                      `json:"address_template,omitempty" doc:"The local part of that address, using {project} and {org}; default {project}.{org}. Needs sender_domain."`
		SES             *OrganizationEmailSESInput  `json:"ses,omitempty" doc:"Required for kind ses, and refused for smtp."`
		SMTP            *OrganizationEmailSMTPInput `json:"smtp,omitempty" doc:"Required for kind smtp, and refused for ses."`
	}
}

// OrganizationEmailTestOutput is the answer of the test send.
type OrganizationEmailTestOutput struct {
	Body struct {
		SentTo    string `json:"sent_to" doc:"The caller's own address, the only one a test goes to."`
		MessageID string `json:"message_id,omitempty"`
	}
}

// OrganizationEmailAPI serves the organization email routes.
type OrganizationEmailAPI struct {
	store organizationEmailStore
	box   *secretbox.Box
	log   *zap.Logger
	// newSender builds the backend a test send uses; mail.New in production.
	newSender func(mail.Config) (mail.Sender, error)
	// lookup resolves an SMTP host; LookupMCPHost in production.
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// dial opens the connection once the address is judged public;
	// net.Dialer in production.
	dial func(ctx context.Context, network, address string) (net.Conn, error)
	// now is the clock of the test rate limit; time.Now in production.
	now func() time.Time

	testMu    sync.Mutex
	testTimes map[pgtype.UUID][]time.Time
}

// allowTest records a test send for org and reports whether it is within
// emailTestMax per emailTestWindow. A refused one is not recorded.
func (a *OrganizationEmailAPI) allowTest(org pgtype.UUID) bool {
	now := a.now()
	a.testMu.Lock()
	defer a.testMu.Unlock()
	if a.testTimes == nil {
		a.testTimes = map[pgtype.UUID][]time.Time{}
	}
	recent := a.testTimes[org][:0:0]
	for _, t := range a.testTimes[org] {
		if now.Sub(t) < emailTestWindow {
			recent = append(recent, t)
		}
	}
	if len(recent) >= emailTestMax {
		a.testTimes[org] = recent
		return false
	}
	a.testTimes[org] = append(recent, now)
	return true
}

// NewOrganizationEmailAPI returns the handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil.
func NewOrganizationEmailAPI(pool *pgxpool.Pool, box *secretbox.Box, log *zap.Logger) *OrganizationEmailAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &OrganizationEmailAPI{box: box, log: log.With(zap.String("scope", logging.ScopeAPI)),
		newSender: mail.New, lookup: LookupMCPHost, dial: (&net.Dialer{}).DialContext, now: time.Now}
	if pool != nil {
		a.store = pgOrganizationEmailStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

func (a *OrganizationEmailAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the organization email store failed; try again")
}

func errEmail(msg string) error { return huma.Error422UnprocessableEntity(msg) }

func organizationEmailAnswer(b emailBackend) OrganizationEmailSettings {
	at := b.UpdatedAt
	out := OrganizationEmailSettings{Configured: true, Kind: b.Kind, Enabled: b.Enabled, SenderAddress: b.SenderAddress,
		SenderDomain: b.SenderDomain, AddressTemplate: b.AddressTemplate, UpdatedBy: b.UpdatedBy, UpdatedAt: &at}
	switch b.Kind {
	case mail.KindSES:
		out.SES = &OrganizationEmailSES{Region: b.SESRegion, AccessKeyID: b.SESAccessKeyID, HasSecret: b.SESSecret != ""}
	case mail.KindSMTP:
		out.SMTP = &OrganizationEmailSMTP{Host: b.SMTPHost, Port: b.SMTPPort, TLS: b.SMTPTLS,
			Username: b.SMTPUsername, HasPassword: b.SMTPPassword != ""}
	}
	return out
}

// getBackend reads the organization's backend. found is false when it has none.
func (a *OrganizationEmailAPI) getBackend(ctx context.Context, q interface {
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
}, org pgtype.UUID) (b emailBackend, found bool, err error) {
	row, err := q.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: integrations.KindEmail})
	if errors.Is(err, pgx.ErrNoRows) {
		return b, false, nil
	} else if err != nil {
		return b, false, err
	}
	b, err = a.decodeEmail(row)
	return b, err == nil || errors.Is(err, errUnreadableSecrets), err
}

// Get is GET /api/v1/orgs/{orgID}/email.
func (a *OrganizationEmailAPI) Get(ctx context.Context, in *OrganizationEmailInput) (*OrganizationEmailOutput, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	row, found, err := a.getBackend(ctx, a.store, org)
	if errors.Is(err, errUnreadableSecrets) {
		// The settings still show; no secret is reported as stored, so the
		// administrator types them again.
		a.log.Warn("the stored email secrets cannot be opened", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("organization", uuidString(org)), zap.Error(err))
	} else if err != nil {
		return nil, a.internal(ctx, "read the organization email backend", err)
	} else if !found {
		return &OrganizationEmailOutput{}, nil
	}
	return &OrganizationEmailOutput{Body: organizationEmailAnswer(row)}, nil
}

// checkSMTPHost reports why host may not be saved, or nil. It is a snapshot,
// not the guard: an IPv4 literal must be public, and a name must be dotted,
// not a cluster or local suffix, have a last label with a letter in it, and
// resolve now only to public addresses. A last label such as 0x7f has a letter
// and is not caught here, and DNS can change after the save, which is why
// guardedDial checks again, on the address it dials, at every send. IPv6
// literals are refused as not valid host names.
func (a *OrganizationEmailAPI) checkSMTPHost(ctx context.Context, host string) error {
	if !smtpHostName.MatchString(host) {
		return errEmail("the SMTP host must be a DNS name or an IP address")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return emailAddrError(CheckMCPAddr(addr))
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if !strings.Contains(name, ".") {
		return errEmail("the SMTP host must be a fully qualified public name")
	}
	for _, s := range mcpBlockedSuffixes {
		if strings.HasSuffix(name, s) {
			return errEmail("the SMTP host is a cluster or local name, not a public one")
		}
	}
	// A last label with no letter (2130706433, 0x7f) is an IPv4 address in a
	// spelling the resolver may accept and netip does not.
	if !strings.ContainsAny(name[strings.LastIndex(name, ".")+1:], "abcdefghijklmnopqrstuvwxyz") {
		return errEmail("the SMTP host is not a valid public name")
	}
	lctx, cancel := context.WithTimeout(ctx, mcpDNSTimeout)
	defer cancel()
	addrs, err := a.lookup(lctx, name)
	if err != nil || len(addrs) == 0 {
		return errEmail("the SMTP host could not be resolved")
	}
	for _, ad := range addrs {
		if err := CheckMCPAddr(ad); err != nil {
			return emailAddrError(err)
		}
	}
	return nil
}

func emailAddrError(err error) error {
	if err == nil {
		return nil
	}
	return errEmail("the SMTP host is not a public address: loopback, private, link-local, shared, multicast, reserved and cluster addresses are refused")
}

// guardedDial is the mail.DialFunc of a send: it resolves the host, refuses
// it unless every address is public, and dials the address it checked, so the
// answer judged is the answer called (no DNS rebinding between the save's
// check and the send).
func (a *OrganizationEmailAPI) guardedDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var addrs []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		addrs = []netip.Addr{ip}
	} else if addrs, err = a.lookup(ctx, host); err != nil || len(addrs) == 0 {
		return nil, errors.New("the SMTP host could not be resolved")
	}
	for _, ad := range addrs {
		if err := CheckMCPAddr(ad); err != nil {
			return nil, errors.New("the SMTP host is not a public address")
		}
	}
	var last error
	for _, ad := range addrs {
		c, err := a.dial(ctx, network, net.JoinHostPort(ad.Unmap().String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

func validSecret(s string) bool {
	if s == "" || len(s) > maxEmailSecret || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// Set is PUT /api/v1/orgs/{orgID}/email. It replaces the backend, sealing the
// secrets it was given and keeping the stored ones it was not (see the
// package comment for when), and writes the audit row in the same
// transaction.
func (a *OrganizationEmailAPI) Set(ctx context.Context, in *SetOrganizationEmailInput) (*OrganizationEmailOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can change an organization's email backend")
	}
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	b := &in.Body
	id := mail.Identity{Address: strings.TrimSpace(b.SenderAddress), Domain: strings.TrimSpace(b.SenderDomain), Template: strings.TrimSpace(b.AddressTemplate)}
	if err := id.Validate(); err != nil {
		return nil, errEmail(strings.TrimPrefix(err.Error(), mail.ErrInvalid.Error()+": "))
	}
	enabled := b.Enabled == nil || *b.Enabled
	next := emailBackend{emailConfigDoc: emailConfigDoc{Kind: b.Kind, SenderAddress: id.Address, SenderDomain: id.Domain, AddressTemplate: id.Template}}
	switch b.Kind {
	case mail.KindSES:
		if b.SES == nil || b.SMTP != nil {
			return nil, errEmail("kind ses takes the ses settings and no smtp settings")
		}
		if !mail.ValidRegion(b.SES.Region) {
			return nil, errEmail("the SES region is not an AWS region name such as us-east-1")
		}
		if !sesAccessKeyID.MatchString(b.SES.AccessKeyID) {
			return nil, errEmail("the SES access key id is not 16 to 128 letters and digits")
		}
		next.SESRegion, next.SESAccessKeyID = b.SES.Region, b.SES.AccessKeyID
	case mail.KindSMTP:
		if b.SMTP == nil || b.SES != nil {
			return nil, errEmail("kind smtp takes the smtp settings and no ses settings")
		}
		h := b.SMTP
		h.Host = strings.TrimSpace(h.Host)
		// The port range and the tls enum are the request schema's (huma
		// answers 422 before this runs), pinned by TestOrganizationEmailValidation.
		if h.Username == "" && h.Password != "" {
			return nil, errEmail("an SMTP password needs a username")
		}
		if h.Username != "" && (!validSecret(h.Username) || len(h.Username) > 256) {
			return nil, errEmail("the SMTP username is empty, too long or has a control character")
		}
		if err := a.checkSMTPHost(ctx, h.Host); err != nil {
			return nil, err
		}
		next.SMTPHost, next.SMTPPort, next.SMTPTLS, next.SMTPUsername = h.Host, h.Port, h.TLS, h.Username
	default:
		return nil, errEmail("kind must be ses or smtp")
	}

	var out *OrganizationEmailOutput
	err = a.store.inTx(ctx, func(tx organizationEmailTx) error {
		if _, err := tx.LockOrganizationForEmail(ctx, org); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchOrganization()
		} else if err != nil {
			return a.internal(ctx, "lock organization", err)
		}
		prevRow, err := tx.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: integrations.KindEmail})
		had := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return a.internal(ctx, "read the organization email backend", err)
		}
		var prev emailBackend
		rowID := prevRow.ID
		if had {
			if prev, err = a.decodeEmail(prevRow); errors.Is(err, errUnreadableSecrets) {
				// A row sealed under a lost key must not lock the backend: the
				// save carries on with no previous secrets, keeps the row id,
				// and needs the secrets typed again.
				a.log.Warn("the stored email secrets cannot be opened; replacing them", zap.String("request_id", RequestIDFromContext(ctx)),
					zap.String("organization", uuidString(org)), zap.Error(err))
			} else if err != nil {
				return a.internal(ctx, "read the stored email backend", err)
			}
		} else if rowID, err = newUUID(); err != nil {
			return a.internal(ctx, "mint integration id", err)
		}
		switch b.Kind {
		case mail.KindSES:
			switch {
			case b.SES.SecretAccessKey != "":
				if !validSecret(b.SES.SecretAccessKey) {
					return errEmail("the SES secret access key is too long or has a control character")
				}
				next.SESSecret = b.SES.SecretAccessKey
			case had && prev.SESAccessKeyID == b.SES.AccessKeyID && prev.SESSecret != "":
				next.SESSecret = prev.SESSecret
			default:
				return errEmail("secret_access_key is needed: there is none stored for this access key id")
			}
		case mail.KindSMTP:
			h := b.SMTP
			switch {
			case h.Username == "":
				// A relay with no login: no password either.
			case h.Password != "":
				if !validSecret(h.Password) {
					return errEmail("the SMTP password is too long or has a control character")
				}
				next.SMTPPassword = h.Password
			case had && prev.SMTPHost == h.Host && prev.SMTPPort == h.Port &&
				prev.SMTPUsername == h.Username && prev.SMTPPassword != "":
				next.SMTPPassword = prev.SMTPPassword
			default:
				return errEmail("password is needed: it is only kept while the host, port and username are unchanged")
			}
		}
		raw, err := json.Marshal(next.emailConfigDoc)
		if err != nil {
			return a.internal(ctx, "encode the email config", err)
		}
		arg := sqlc.UpsertOrganizationIntegrationParams{ID: rowID, OrganizationID: org, Kind: integrations.KindEmail, Enabled: enabled,
			Config: raw, SecretsVersion: integrationSecretsVersion, UpdatedBy: s.UserID}
		if secrets := next.secretsMap(); len(secrets) > 0 {
			if a.box == nil {
				return a.internal(ctx, "seal the email secrets", errors.New("no credentials key"))
			}
			if arg.SecretsCiphertext, err = sealMap(a.box, integrationAAD(rowID, integrationColSecrets), secrets); err != nil {
				return a.internal(ctx, "seal the email secrets", err)
			}
		}
		row, err := tx.UpsertOrganizationIntegration(ctx, arg)
		if err != nil {
			return a.internal(ctx, "store the organization email backend", err)
		}
		auditID, err := newUUID()
		if err != nil {
			return a.internal(ctx, "mint audit id", err)
		}
		if err := tx.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: auditID, OrganizationID: org, Actor: s.UserID,
			Kind: "email", Action: "set", Subject: b.Kind}); err != nil {
			return a.internal(ctx, "write organization audit event", err)
		}
		stored, err := a.decodeEmail(row)
		if err != nil {
			return a.internal(ctx, "read the stored email backend", err)
		}
		out = &OrganizationEmailOutput{Body: organizationEmailAnswer(stored)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("organization email backend changed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("organization", uuidString(org)), zap.String("kind", b.Kind), zap.Bool("enabled", enabled), zap.String("by", s.UserID))
	return out, nil
}

// config builds a mail.Config from a stored backend for a send.
func (a *OrganizationEmailAPI) config(b emailBackend) (mail.Config, []string, error) {
	switch b.Kind {
	case mail.KindSES:
		if b.SESSecret == "" {
			return mail.Config{}, nil, errors.New("the SES backend has no secret access key")
		}
		return mail.Config{Kind: mail.KindSES, SES: mail.SESConfig{Region: b.SESRegion, AccessKeyID: b.SESAccessKeyID, SecretAccessKey: b.SESSecret}},
			[]string{b.SESSecret}, nil
	case mail.KindSMTP:
		return mail.Config{Kind: mail.KindSMTP, SMTP: mail.SMTPConfig{Host: b.SMTPHost, Port: b.SMTPPort, TLS: b.SMTPTLS,
			Username: b.SMTPUsername, Password: b.SMTPPassword, Dial: a.guardedDial}}, []string{b.SMTPPassword}, nil
	}
	return mail.Config{}, nil, fmt.Errorf("unknown email backend kind %q", b.Kind)
}

// SenderFor is the sender an organization's agents use: the open backend, and
// the identity its From address is chosen with. It is what IMM-2754's Huddle
// Mail tool calls. enabled is false for a backend that is switched off, which
// sends nothing; found is false when there is none.
func (a *OrganizationEmailAPI) SenderFor(ctx context.Context, org pgtype.UUID) (sender mail.Sender, id mail.Identity, secrets []string, found, enabled bool, err error) {
	row, found, err := a.getBackend(ctx, a.store, org)
	if err != nil {
		return nil, id, nil, false, false, err
	} else if !found {
		return nil, id, nil, false, false, nil
	}
	id = mail.Identity{Address: row.SenderAddress, Domain: row.SenderDomain, Template: row.AddressTemplate}
	if !row.Enabled {
		return nil, id, nil, true, false, nil
	}
	cfg, secrets, err := a.config(row)
	if err != nil {
		return nil, id, nil, true, true, err
	}
	sender, err = a.newSender(cfg)
	return sender, id, secrets, true, true, err
}

// Test is POST /api/v1/orgs/{orgID}/email/test: one message to the caller's
// own address through the saved backend, whether or not it is enabled, so an
// administrator can check it before switching it on. A backend's refusal is
// 502 with its text, which has had the secrets removed.
func (a *OrganizationEmailAPI) Test(ctx context.Context, in *OrganizationEmailInput) (*OrganizationEmailTestOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can send a test email")
	}
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(s.Email) == "" {
		return nil, errEmail("your account has no email address to send the test to")
	}
	orgRow, err := a.store.GetOrganization(ctx, org)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchOrganization()
	} else if err != nil {
		return nil, a.internal(ctx, "read organization", err)
	}
	row, found, err := a.getBackend(ctx, a.store, org)
	if err != nil {
		return nil, a.internal(ctx, "read the organization email backend", err)
	} else if !found {
		return nil, huma.Error409Conflict("this organization has no email backend yet: save one first")
	}
	cfg, secrets, err := a.config(row)
	if err != nil {
		return nil, a.internal(ctx, "open the organization email credentials", err)
	}
	sender, err := a.newSender(cfg)
	if err != nil {
		return nil, errEmail("the saved email backend cannot be used: " + mail.Redact(err, secrets...))
	}
	if !a.allowTest(org) {
		return nil, huma.Error429TooManyRequests(fmt.Sprintf("at most %d test emails every %d minutes for an organization: try again later", emailTestMax, int(emailTestWindow.Minutes())))
	}
	sctx, cancel := context.WithTimeout(ctx, emailSendTimeout)
	defer cancel()
	msgID, err := sender.Send(sctx, mail.Message{
		From:    mail.Address{Name: orgRow.Name, Email: row.SenderAddress},
		To:      []string{s.Email},
		Subject: "Huddle test email for " + orgRow.Name,
		Text: "This is a test message from Huddle.\n\n" +
			"The email backend of " + orgRow.Name + " (" + row.Kind + ") accepted it, so agents in this organization can send mail through it once it is enabled.\n" +
			"It was sent to you only, because you asked for it on the organization's Email settings.\n",
	})
	if err != nil {
		a.log.Warn("organization email test failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("organization", uuidString(org)), zap.String("error", mail.Redact(err, secrets...)), zap.String("cause", mail.Redact(rootCause(err), secrets...)))
		// A failure to reach the server says only that: its address, banner
		// or certificate are for the log, so a test cannot probe a host.
		var ce *mail.ConnectError
		if errors.As(err, &ce) {
			return nil, huma.Error502BadGateway("could not reach the SMTP server: check the host, the port and the encryption")
		}
		return nil, huma.Error502BadGateway("the email backend did not send the test message: " + mail.Redact(err, secrets...))
	}
	a.log.Info("organization email test sent", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("organization", uuidString(org)), zap.String("kind", row.Kind), zap.String("by", s.UserID))
	out := &OrganizationEmailTestOutput{}
	out.Body.SentTo, out.Body.MessageID = s.Email, msgID
	return out, nil
}

// rootCause is the innermost error of err's chain, which for a ConnectError is
// the dial or handshake failure its fixed text leaves out.
func rootCause(err error) error {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err
		}
		err = next
	}
}
