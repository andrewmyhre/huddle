package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/mail"
	"net/textproto"
	"path"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aws/smithy-go"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/files/brokerclient"
	huddlemail "github.com/andrewmyhre/huddle/mail"
)

// Huddle Mail (IMM-2754, epic IMM-2752): a built-in MCP server the API's MCP
// proxy serves itself. It has no URL, no credential and no pod. A session
// whose project has opted in (project_huddle_mail) lists it in its launch
// config like any other server, so the agent sees mcp__huddle_mail__send_email,
// and the harness reaches it only through the same McpListTools and
// McpCallTool messages, so every call goes through the harness's per-call
// approval (an MCP tool is never allowed by a permission mode) and the
// session's notices.
//
// Every guard below runs on the server, from stored rows, and never from
// anything the session or the model says:
//
//   - the project must have opted in, checked on every list and call, so
//     removing it stops a session that was launched with it;
//   - each recipient must be a user row with a non-empty email (the sign-in
//     keeps an address only when the provider verified it) who is not
//     blocked, and the message goes to the address as the users table stores
//     it. There is no tool that lists or searches users;
//   - the organization must have an enabled email backend;
//   - a session and an organization may send only so much per hour, counted
//     from the audit rows, failures included;
//   - an attachment is a project file path, checked as a plain relative path
//     here and confined to the project's folder by the files broker.
//
// The From name is "<Project> (<Organization>)" and Reply-To is the session's
// starter, so a reply reaches a person. The approval prompt shows the tool
// input (recipients, subject, text), so the person approving sees what will
// be sent. The refusals below run after that approval, because the harness
// asks before the API is told of the call; a refused call is a tool error
// and nothing was sent.

// HuddleMailServer is the built-in server's name: its tools are
// mcp__huddle_mail__<tool>. validateMCPName refuses it, so no project server
// can take it.
const HuddleMailServer = "huddle_mail"

// HuddleMailToolSend is the one tool.
const HuddleMailToolSend = "send_email"

// The limits of one call and of a window.
const (
	huddleMailMaxRecipients = 10
	huddleMailMaxSubject    = 200
	huddleMailMaxText       = 8 << 10
	// huddleMailMaxArgs bounds the raw arguments of a call. The approval
	// prompt shows the tool input cut at 16 KiB, so a call whose arguments
	// are over this is refused whole: everything the call carries (to, cc,
	// attachments) is always inside what the person approving can read.
	huddleMailMaxArgs = 12 << 10
	// huddleMailSessionMax and huddleMailOrgMax are the attempts a session
	// and an organization may make in huddleMailWindow.
	huddleMailSessionMax  = 10
	huddleMailOrgMax      = 50
	huddleMailWindow      = time.Hour
	huddleMailSendTimeout = 30 * time.Second
)

const errAttachmentPath = "attachment %s is not a project file path: use a path relative to the project folder, with no .. and no leading slash"

// NoticeMailSent is the session notice of a message that was sent.
const NoticeMailSent = "mail_sent"

// huddleMailStore is the queries Huddle Mail reads and writes; *sqlc.Queries
// is one.
type huddleMailStore interface {
	IsProjectHuddleMailEnabled(ctx context.Context, projectID pgtype.UUID) (bool, error)
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	GetHuddleMailRecipient(ctx context.Context, email string) (sqlc.GetHuddleMailRecipientRow, error)
	GetUsersBySubject(ctx context.Context, subjects []string) ([]sqlc.User, error)
	CountHuddleMailSendsBySession(ctx context.Context, arg sqlc.CountHuddleMailSendsBySessionParams) (int64, error)
	CountHuddleMailSendsByOrganization(ctx context.Context, arg sqlc.CountHuddleMailSendsByOrganizationParams) (int64, error)
	InsertHuddleMailSend(ctx context.Context, arg sqlc.InsertHuddleMailSendParams) error
	SettleHuddleMailSend(ctx context.Context, arg sqlc.SettleHuddleMailSendParams) error
}

// HuddleMailSenders is OrganizationEmailAPI.SenderFor: an organization's
// open sender, its address identity and the secrets to remove from an error.
type HuddleMailSenders func(ctx context.Context, org pgtype.UUID) (sender huddlemail.Sender, id huddlemail.Identity, secrets []string, found, enabled bool, err error)

// HuddleMail is the built-in server.
type HuddleMail struct {
	store   huddleMailStore
	senders HuddleMailSenders
	files   ProjectFileReader
	log     *zap.Logger
	now     func() time.Time
	// mu makes the count of a window and the write of the attempt one step
	// in this process.
	mu sync.Mutex
}

// NewHuddleMail returns the built-in server. files may be nil: an attachment
// is then refused.
func NewHuddleMail(store huddleMailStore, senders HuddleMailSenders, files ProjectFileReader, log *zap.Logger) *HuddleMail {
	if log == nil {
		log = zap.NewNop()
	}
	return &HuddleMail{store: store, senders: senders, files: files, log: log, now: time.Now}
}

// Names wraps a launch's server-name source: the project's enabled servers,
// plus huddle_mail when the project has opted in. A failure to read the
// opt-in leaves the built-in out and logs; it never fails the launch.
func (h *HuddleMail) Names(base func(ctx context.Context, project pgtype.UUID) ([]string, error)) func(ctx context.Context, project pgtype.UUID) ([]string, error) {
	return func(ctx context.Context, project pgtype.UUID) ([]string, error) {
		var names []string
		var err error
		if base != nil {
			if names, err = base(ctx, project); err != nil {
				return nil, err
			}
		}
		on, err := h.Enabled(ctx, project)
		if err != nil {
			h.log.Warn("huddle mail: read the project's opt-in failed", zap.String("project_id", uuidString(project)), zap.Error(err))
			return names, nil
		}
		if on {
			names = append(names, HuddleMailServer)
		}
		return names, nil
	}
}

// Enabled reports whether the project has opted in.
func (h *HuddleMail) Enabled(ctx context.Context, project pgtype.UUID) (bool, error) {
	return h.store.IsProjectHuddleMailEnabled(ctx, project)
}

// huddleMailToolsJSON is the tools/list answer: a JSON array of tool objects.
const huddleMailToolsJSON = `[{"name":"send_email","description":"Send an email from this project to people who use Huddle. Every recipient must be a Huddle user with a verified email address; any other address is refused, and there is no way to look users up, so ask the person for the address. The message comes from the project and organization, and replies go to the person who started this session. Attachments are files of this project, by path. A person approves each send and sees all of this input, so write the subject and text for the recipient to read. The whole call must be at most 12 KiB.","inputSchema":{"type":"object","properties":{"to":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":10,"description":"Recipient email addresses."},"cc":{"type":"array","items":{"type":"string"},"maxItems":10,"description":"Cc email addresses. At most 10 recipients in to and cc together."},"subject":{"type":"string","minLength":1,"maxLength":200},"text":{"type":"string","minLength":1,"maxLength":8192,"description":"The plain text body, at most 8 KiB. Plain text only: there is no HTML body."},"attachments":{"type":"array","items":{"type":"string"},"maxItems":5,"description":"Paths of project files relative to the project folder, such as reports/q3.csv. At most 5 files and 10 MiB together."}},"required":["to","subject","text"],"additionalProperties":false}}]`

// List is the built-in server's tools/list, or a refusal text.
func (h *HuddleMail) List(ctx context.Context, project pgtype.UUID) (string, error) {
	if err := h.mustBeOn(ctx, project); err != nil {
		return "", err
	}
	return huddleMailToolsJSON, nil
}

// huddleMailRefusal is a refusal the model is told, in words that name no
// secret, host or other user.
type huddleMailRefusal string

func (e huddleMailRefusal) Error() string { return string(e) }

func refuse(format string, args ...any) error {
	return huddleMailRefusal(fmt.Sprintf(format, args...))
}

func (h *HuddleMail) mustBeOn(ctx context.Context, project pgtype.UUID) error {
	on, err := h.Enabled(ctx, project)
	if err != nil {
		h.log.Warn("huddle mail: read the project's opt-in failed", zap.String("project_id", uuidString(project)), zap.Error(err))
		return errors.New("Huddle Mail could not be checked; try again")
	}
	if !on {
		return refuse("Huddle Mail is not enabled for this project: a project manager adds it on the project's MCP servers tab")
	}
	return nil
}

// HuddleMailCall is one tools/call of a session.
type HuddleMailCall struct {
	Project pgtype.UUID
	Session pgtype.UUID
	// StartedBy is the subject of the person who started the session.
	StartedBy string
	Tool      string
	// Args is the call's arguments, JSON.
	Args string
}

// HuddleMailResult is what the model is told, and the notice the session
// shows when something was sent.
type HuddleMailResult struct {
	Text    string
	IsError bool
	// Notice is the session notice text, empty unless a message was sent.
	Notice string
}

func failed(err error) HuddleMailResult {
	var r huddleMailRefusal
	if errors.As(err, &r) {
		return HuddleMailResult{Text: string(r), IsError: true}
	}
	return HuddleMailResult{Text: "Huddle Mail failed: " + err.Error(), IsError: true}
}

type sendArgs struct {
	To          []string `json:"to"`
	Cc          []string `json:"cc"`
	Subject     string   `json:"subject"`
	Text        string   `json:"text"`
	Attachments []string `json:"attachments"`
}

// Call runs the tool. It sends nothing unless every guard passes.
func (h *HuddleMail) Call(ctx context.Context, c HuddleMailCall) HuddleMailResult {
	if err := h.mustBeOn(ctx, c.Project); err != nil {
		return failed(err)
	}
	if c.Tool != HuddleMailToolSend {
		return failed(refuse("Huddle Mail has no tool %s", quoteName(c.Tool)))
	}
	if len(c.Args) > huddleMailMaxArgs {
		return failed(refuse("the call is over %d bytes: the person approving it can read only that much, so shorten the text", huddleMailMaxArgs))
	}
	var in sendArgs
	dec := json.NewDecoder(strings.NewReader(c.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || dec.More() {
		return failed(refuse("the arguments are not valid: send_email takes to, cc, subject, text and attachments"))
	}
	if err := checkSendArgs(in); err != nil {
		return failed(err)
	}
	res, err := h.send(ctx, c, in)
	if err != nil {
		return failed(err)
	}
	return res
}

func checkSendArgs(in sendArgs) error {
	switch {
	case len(in.To) == 0:
		return refuse("there is no recipient: give at least one address in to")
	case len(in.To)+len(in.Cc) > huddleMailMaxRecipients:
		return refuse("at most %d recipients in to and cc together", huddleMailMaxRecipients)
	case strings.TrimSpace(in.Subject) == "" || len(in.Subject) > huddleMailMaxSubject:
		return refuse("the subject must be 1 to %d bytes", huddleMailMaxSubject)
	case strings.TrimSpace(in.Text) == "":
		return refuse("the text body is empty")
	case len(in.Text) > huddleMailMaxText:
		return refuse("the text body may be at most %d bytes", huddleMailMaxText)
	case len(in.Attachments) > huddlemail.MaxAttachments:
		return refuse("at most %d attachments", huddlemail.MaxAttachments)
	}
	if strings.ContainsAny(in.Subject, "\r\n\x00") || !utf8.ValidString(in.Subject) || !utf8.ValidString(in.Text) {
		return refuse("the subject must be one line of text")
	}
	for _, p := range in.Attachments {
		if err := checkProjectPath(p); err != nil {
			return refuse(errAttachmentPath, quoteName(p))
		}
	}
	return nil
}

func (h *HuddleMail) send(ctx context.Context, c HuddleMailCall, in sendArgs) (HuddleMailResult, error) {
	project, err := h.store.GetProject(ctx, c.Project)
	if err != nil {
		return HuddleMailResult{}, h.internal("read the project", err)
	}
	org, err := h.store.GetOrganization(ctx, project.OrganizationID)
	if err != nil {
		return HuddleMailResult{}, h.internal("read the organization", err)
	}
	sender, ident, secrets, found, enabled, err := h.senders(ctx, project.OrganizationID)
	switch {
	case err != nil:
		return HuddleMailResult{}, h.internal("open the organization's email backend", err)
	case !found:
		return HuddleMailResult{}, refuse("this organization has no email backend, so no email can be sent: an organization administrator sets one up in the organization's Email settings")
	case !enabled:
		return HuddleMailResult{}, refuse("this organization's email backend is switched off, so no email can be sent")
	}

	to, err := h.recipients(ctx, in.To)
	if err != nil {
		return HuddleMailResult{}, err
	}
	cc, err := h.recipients(ctx, in.Cc)
	if err != nil {
		return HuddleMailResult{}, err
	}
	// An address in both lists is mailed once, in to.
	cc = without(cc, to)

	from, err := ident.AddressFor(project.Slug, org.Slug)
	if err != nil {
		return HuddleMailResult{}, h.internal("choose the sender address", err)
	}
	replyTo := h.starterEmail(ctx, c.StartedBy)

	sendID, err := h.reserve(ctx, c, project, append(append([]string(nil), to...), cc...), in.Subject)
	if err != nil {
		return HuddleMailResult{}, err
	}
	settle := func(status, msgID string) {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := h.store.SettleHuddleMailSend(sctx, sqlc.SettleHuddleMailSendParams{ID: sendID, Status: status, MessageID: msgID}); err != nil {
			h.log.Warn("huddle mail: settle the audit row failed", zap.String("send_id", uuidString(sendID)), zap.Error(err))
		}
	}

	attachments, err := h.readAttachments(ctx, c.Project, in.Attachments)
	if err != nil {
		settle("failed", "")
		return HuddleMailResult{}, err
	}

	label := mailLabel(project.Name, org.Name)
	msg := huddlemail.Message{
		From:        huddlemail.Address{Name: label, Email: from},
		ReplyTo:     replyTo,
		To:          to,
		Cc:          cc,
		Subject:     in.Subject,
		Text:        in.Text + "\n\n-- \nSent by a Huddle agent in " + label + "\n",
		Attachments: attachments,
	}
	if err := msg.Validate(); err != nil {
		settle("failed", "")
		return HuddleMailResult{}, refuse("the message was refused: %s", strings.TrimPrefix(err.Error(), "invalid message: "))
	}
	sctx, cancel := context.WithTimeout(ctx, huddleMailSendTimeout)
	defer cancel()
	msgID, err := sender.Send(sctx, msg)
	if err != nil {
		h.log.Warn("huddle mail: the backend did not send", zap.String("project_id", uuidString(c.Project)),
			zap.String("organization", uuidString(project.OrganizationID)), zap.String("error", huddlemail.Redact(err, secrets...)))
		// A call cut off by a cancelled or expired context may have reached
		// the backend, so it is not known to have failed.
		if sctx.Err() != nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			settle("unknown", "")
			return HuddleMailResult{}, refuse("the call was cut off before the email backend answered, so it is not known whether the message was sent: do not retry without asking the person")
		}
		settle("failed", "")
		return HuddleMailResult{}, refuse("%s", backendRefusalText(err))
	}
	settle("sent", msgID)
	h.log.Info("huddle mail: sent", zap.String("project_id", uuidString(c.Project)), zap.String("organization", uuidString(project.OrganizationID)),
		zap.String("session_id", uuidString(c.Session)), zap.String("by", c.StartedBy), zap.Int("recipients", len(to)+len(cc)), zap.String("message_id", msgID))
	all := strings.Join(append(append([]string(nil), to...), cc...), ", ")
	return HuddleMailResult{
		Text:   "Email sent to " + all + ".",
		Notice: "Email sent to " + all + ": " + cleanText(in.Subject, 80),
	}, nil
}

func (h *HuddleMail) internal(what string, err error) error {
	h.log.Warn("huddle mail: "+what+" failed", zap.Error(err))
	return errors.New("Huddle Mail failed; try again")
}

// recipients resolves each address to the user it belongs to, and returns
// the addresses as the users table stores them. Any address that is not a
// Huddle user with a verified email, whatever the reason (never signed in,
// unverified, blocked), is one refusal with the same words, so the answer
// says no more than "not a Huddle user".
func (h *HuddleMail) recipients(ctx context.Context, addrs []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, raw := range addrs {
		a, err := mail.ParseAddress(raw)
		if err != nil || a.Address != raw || strings.ContainsAny(raw, "\r\n\x00") {
			return nil, refuse("%s is not a plain email address", quoteName(raw))
		}
		u, err := h.store.GetHuddleMailRecipient(ctx, raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, refuse("%s is not a Huddle user, so Huddle Mail will not send to it", quoteName(raw))
		}
		if err != nil {
			return nil, h.internal("look up a recipient", err)
		}
		if strings.TrimSpace(u.Email) == "" {
			// The query never returns a user with no verified address; this
			// is the same refusal if it ever did.
			return nil, refuse("%s is not a Huddle user, so Huddle Mail will not send to it", quoteName(raw))
		}
		key := strings.ToLower(u.Email)
		if !seen[key] {
			seen[key] = true
			out = append(out, u.Email)
		}
	}
	return out, nil
}

func without(list, drop []string) []string {
	var out []string
	for _, a := range list {
		keep := true
		for _, d := range drop {
			keep = keep && !strings.EqualFold(a, d)
		}
		if keep {
			out = append(out, a)
		}
	}
	return out
}

// starterEmail is the verified address of the person who started the
// session, or "" when they have none (then the message has no Reply-To).
func (h *HuddleMail) starterEmail(ctx context.Context, subject string) string {
	users, err := h.store.GetUsersBySubject(ctx, []string{subject})
	if err != nil || len(users) != 1 {
		return ""
	}
	e := users[0].Email
	if _, perr := mail.ParseAddress(e); perr != nil || strings.ContainsAny(e, "\r\n\x00") {
		return ""
	}
	return e
}

// reserve counts the session's and the organization's attempts in the window
// and, under the limits, writes this one as pending. A refused attempt writes
// nothing.
func (h *HuddleMail) reserve(ctx context.Context, c HuddleMailCall, project sqlc.Project, recipients []string, subject string) (pgtype.UUID, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	since := pgtype.Timestamptz{Time: h.now().Add(-huddleMailWindow), Valid: true}
	ns, err := h.store.CountHuddleMailSendsBySession(ctx, sqlc.CountHuddleMailSendsBySessionParams{SessionID: c.Session, Since: since})
	if err != nil {
		return pgtype.UUID{}, h.internal("count the session's sends", err)
	}
	if ns >= huddleMailSessionMax {
		return pgtype.UUID{}, refuse("this session has sent %d emails in the last hour, which is the limit: try again later", huddleMailSessionMax)
	}
	no, err := h.store.CountHuddleMailSendsByOrganization(ctx, sqlc.CountHuddleMailSendsByOrganizationParams{OrganizationID: project.OrganizationID, Since: since})
	if err != nil {
		return pgtype.UUID{}, h.internal("count the organization's sends", err)
	}
	if no >= huddleMailOrgMax {
		return pgtype.UUID{}, refuse("this organization's agents have sent %d emails in the last hour, which is the limit: try again later", huddleMailOrgMax)
	}
	id, err := newUUID()
	if err != nil {
		return id, h.internal("make an audit id", err)
	}
	if err := h.store.InsertHuddleMailSend(ctx, sqlc.InsertHuddleMailSendParams{
		ID: id, ProjectID: c.Project, ProjectName: cleanText(project.Name, 200), OrganizationID: project.OrganizationID, SessionID: c.Session,
		SentBy: c.StartedBy, Recipients: recipients, Subject: cleanText(subject, huddleMailMaxSubject)}); err != nil {
		return id, h.internal("write the audit row", err)
	}
	return id, nil
}

// readAttachments reads the project files named, in order, at most
// MaxAttachmentBytes together. The path was checked as a plain relative path
// by checkSendArgs; the files broker confines it to the project's folder
// again, as os.Root, so a symlink inside the folder cannot leave it either.
func (h *HuddleMail) readAttachments(ctx context.Context, project pgtype.UUID, paths []string) ([]huddlemail.Attachment, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if h.files == nil {
		return nil, refuse("project files are not available on this server, so nothing can be attached")
	}
	var out []huddlemail.Attachment
	total := 0
	for _, p := range paths {
		if err := checkProjectPath(p); err != nil {
			return nil, refuse(errAttachmentPath, quoteName(p))
		}
		c, err := h.files.Content(ctx, uuidString(project), p, brokerclient.ReadOptions{})
		if err != nil {
			switch {
			case errors.Is(err, brokerclient.ErrNotFound):
				return nil, refuse("attachment %s: no such file in the project's files", quoteName(p))
			case errors.Is(err, brokerclient.ErrUnprocessable):
				return nil, refuse("attachment %s is not a file", quoteName(p))
			case errors.Is(err, brokerclient.ErrBadRequest), errors.Is(err, brokerclient.ErrForbidden):
				return nil, refuse("attachment %s cannot be read", quoteName(p))
			case errors.Is(err, brokerclient.ErrTooLarge):
				return nil, refuse("attachment %s is larger than the %d byte limit", quoteName(p), huddlemail.MaxAttachmentBytes)
			}
			return nil, h.internal("read an attachment", err)
		}
		left := huddlemail.MaxAttachmentBytes - total
		data, err := io.ReadAll(io.LimitReader(c.Body, int64(left)+1))
		c.Body.Close()
		if err != nil {
			return nil, h.internal("read an attachment", err)
		}
		if len(data) > left {
			return nil, refuse("the attachments are over %d bytes together", huddlemail.MaxAttachmentBytes)
		}
		if len(data) == 0 {
			return nil, refuse("attachment %s is empty", quoteName(p))
		}
		total += len(data)
		out = append(out, huddlemail.Attachment{Filename: attachmentFilename(p), ContentType: attachmentType(p), Data: data})
	}
	return out, nil
}

// attachmentFilename is the last segment of a project path, with anything a
// header cannot carry replaced.
func attachmentFilename(p string) string {
	name := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' || r == '/' {
			return '_'
		}
		return r
	}, path.Base(p))
	if name == "" || name == "." {
		return "attachment"
	}
	return cleanText(name, 200)
}

func attachmentType(p string) string {
	t := mime.TypeByExtension(strings.ToLower(path.Ext(p)))
	if mt, _, err := mime.ParseMediaType(t); err == nil && mt != "" {
		return mt
	}
	return "application/octet-stream"
}

// mailLabel is "<Project> (<Organization>)", one line, at most 100 bytes.
func mailLabel(project, org string) string {
	clean := func(s string) string {
		return strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, s))
	}
	return cleanText(clean(project)+" ("+clean(org)+")", 100)
}

// backendRefusalText is what the model is told of a backend's failure: one of
// a few fixed texts, chosen from the kind of error. The backend's own words,
// which can carry ARNs, account ids, hosts and addresses, go to the log only.
func backendRefusalText(err error) string {
	var ce *huddlemail.ConnectError
	var api smithy.APIError
	var tp *textproto.Error
	var netErr net.Error
	switch {
	case errors.As(err, &ce), errors.As(err, &netErr):
		return "the email server could not be reached, so nothing was sent"
	case errors.As(err, &api):
		code := strings.ToLower(api.ErrorCode())
		switch {
		case strings.Contains(code, "throttl"), strings.Contains(code, "toomanyrequests"), strings.Contains(code, "limitexceeded"), strings.Contains(code, "sendingpaused"):
			return "the email backend is throttling this organization, so nothing was sent: try again later"
		case strings.Contains(code, "accessdenied"), strings.Contains(code, "unauthorized"), strings.Contains(code, "invalidclienttokenid"),
			strings.Contains(code, "signaturedoesnotmatch"), strings.Contains(code, "notauthorized"), strings.Contains(code, "expiredtoken"):
			return "the email backend did not authorise the send, so nothing was sent: an organization administrator should check its credentials"
		}
	case errors.As(err, &tp):
		switch {
		case tp.Code == 421 || tp.Code == 450 || tp.Code == 451 || tp.Code == 452:
			return "the email backend is throttling this organization, so nothing was sent: try again later"
		case tp.Code == 530 || tp.Code == 534 || tp.Code == 535 || tp.Code == 538:
			return "the email backend did not authorise the send, so nothing was sent: an organization administrator should check its credentials"
		}
	}
	return "the email backend rejected the message, so nothing was sent"
}

// builtinMCP adapts HuddleMail to the built-in dispatch (IMM-3000).
func (h *HuddleMail) builtinMCP() BuiltinMCPServer { return huddleMailBuiltin{h} }

type huddleMailBuiltin struct{ h *HuddleMail }

func (b huddleMailBuiltin) Enabled(ctx context.Context, p pgtype.UUID) (bool, error) {
	return b.h.Enabled(ctx, p)
}

func (b huddleMailBuiltin) List(ctx context.Context, p pgtype.UUID) (string, error) {
	return b.h.List(ctx, p)
}

func (b huddleMailBuiltin) Call(ctx context.Context, c BuiltinMCPCall) BuiltinMCPResult {
	res := b.h.Call(ctx, HuddleMailCall{Project: c.Project, Session: c.Session, StartedBy: c.StartedBy, Tool: c.Tool, Args: c.Args})
	r := BuiltinMCPResult{Text: res.Text, IsError: res.IsError, Notice: res.Notice}
	if res.Notice != "" {
		r.NoticeCode = NoticeMailSent
	}
	return r
}
