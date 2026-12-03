package server

import (
	"context"
	"errors"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// ConversationImagePath changes the image a session launches with (IMM-2780).
const ConversationImagePath = ConversationPath + "/image"

// NoticeImageChanged is the notice stored in a session's stream when its
// image changed (IMM-2780).
const NoticeImageChanged = "image_changed"

// ChangeImageInput is the request of PUT .../conversations/{conversationID}/image.
type ChangeImageInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	Body      struct {
		ImageID string `json:"image_id" minLength:"1" maxLength:"64" doc:"The catalog image to run the conversation on: one the project allows (GET .../images lists them)."`
	}
}

// ChangeImage is PUT .../conversations/{conversationID}/image (IMM-2780): the
// session launches on another image from its next launch, with its history.
// It takes the checks of a create (createImage: the image must be one the
// project allows, which is one still in the catalog) and Stop's rights, and
// follows ChangeModel's path exactly (changeLaunchRestart and
// changeLaunchStored): a session with a harness running here is stopped, the
// new image id and its current reference are written on the stopped row, and
// it is reopened with end_reason restart so the permission mode is kept; a
// session with no harness only has the image stored. The relaunch resumes the
// same SDK session, whose transcript lives in the project's sessions volume
// under the session id and not in the image, so the history comes with it.
// The stock image is stored as the stock id and keeps following the deploy. A
// choice the session already has changes nothing and writes nothing. Every
// change is audited (kind session_image) and leaves a notice in the stream.
// Sessions the running one dispatched and that are still running keep the
// image they started with; a later dispatch reads this session's stored image.
// 409: single-reply, ended (failed), in flight on another server, or moved
// meanwhile. 422: the project does not allow the image, or the catalog no
// longer has it.
func (a *SessionAPI) ChangeImage(ctx context.Context, in *ChangeImageInput) (*ConversationOutput, error) {
	defer a.wakeStream(in.SessionID)
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	if row.SingleReply {
		return nil, huma.Error409Conflict(errSingleReply.Error())
	}
	project, err := a.project(ctx, uuidString(row.ProjectID))
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Body.ImageID) == "" {
		return nil, huma.Error422UnprocessableEntity("image_id is required: the catalog image to run the conversation on",
			&huma.ErrorDetail{Location: "body.image_id", Message: "required"})
	}
	img, err := a.createImage(ctx, project.ID, strings.TrimSpace(in.Body.ImageID))
	if err != nil {
		return nil, err
	}
	if img.ID == "" {
		// An image id was named, so a launcher that answers with none is a
		// server with no catalog; createImage has already refused that.
		return nil, huma.Error422UnprocessableEntity("this server has no harness image catalog")
	}
	var imageID pgtype.UUID
	if err := imageID.Scan(img.ID); err != nil {
		return nil, a.internal(ctx, "parse the image id", err)
	}
	// The stock image follows the deploy, so its stored reference never
	// differs in effect: only a catalog image re-pins to its current reference.
	if (row.ImageID == imageID || (img.Builtin && !row.ImageID.Valid)) && (img.Builtin || row.ImageReference == img.Reference) {
		return a.detail(ctx, row)
	}
	defer a.listingChanged(row.ProjectID)
	write := func(cur sqlc.Session) (sqlc.Session, error) { return a.writeImage(ctx, cur, img, imageID, by) }
	if a.runner.activeSession(uuidString(row.ID)) != nil {
		return a.changeLaunchRestart(ctx, row, &SessionInput{ProjectID: in.ProjectID, SessionID: in.SessionID}, "image", write)
	}
	return a.changeLaunchStored(ctx, row, write)
}

// writeImage writes img as cur's image with its audit row, then stores the
// notice. cur has no harness: only idle, interrupted and stopped rows match.
func (a *SessionAPI) writeImage(ctx context.Context, cur sqlc.Session, img LaunchedImage, imageID pgtype.UUID, by string) (sqlc.Session, error) {
	auditID, err := newUUID()
	if err != nil {
		return cur, a.internal(ctx, "mint audit id", err)
	}
	was := a.imageLabel(ctx, cur)
	got, err := a.q.ChangeSessionImage(ctx, sqlc.ChangeSessionImageParams{
		ImageID: imageID, ImageReference: img.Reference,
		ID: cur.ID, Generation: cur.Generation, OldImageID: cur.ImageID, OldImageReference: cur.ImageReference,
		AuditID: auditID, ChangedBy: by, OldLabel: was, NewLabel: img.Name,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		now, gerr := a.q.GetSession(ctx, cur.ID)
		switch {
		case errors.Is(gerr, pgx.ErrNoRows):
			return cur, errNoSuchSession()
		case gerr != nil:
			return cur, a.internal(ctx, "read session", gerr)
		case sessionInFlightStatus(now.Status):
			return cur, huma.Error409Conflict(errRunningElsewhere.Error())
		case !sessionResumable(now.Status) && now.Status != SessionStopped:
			return cur, huma.Error409Conflict(errSessionEnded.Error() + " (" + now.Status + ") and its image cannot be changed")
		}
		return cur, huma.Error409Conflict(errRedirectMoved.Error())
	}
	if err != nil {
		return cur, a.internal(ctx, "change session image", err)
	}
	updated := sqlc.Session(got)
	a.storedNotice(ctx, updated, SessionNotice{
		Code: NoticeImageChanged,
		Text: "Image changed from " + was + " to " + img.Name,
	})
	a.log.Info("session image changed",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(cur.ID)),
		zap.String("by", by),
		zap.String("image_id", img.ID))
	return updated, nil
}

// imageLabel names the image row launches with, for the audit row and the
// notice: its catalog name while the project still allows it, else its
// stored reference, and "stock" (the catalog's spelling) for the stock image or a session from before
// images could be chosen.
func (a *SessionAPI) imageLabel(ctx context.Context, row sqlc.Session) string {
	stock := !row.ImageID.Valid || uuidString(row.ImageID) == StockImageID
	if a.launchImage != nil && row.ImageID.Valid {
		if img, err := a.launchImage(ctx, row.ProjectID, uuidString(row.ImageID)); err == nil && img.Name != "" {
			return img.Name
		}
	}
	switch {
	case stock:
		return "stock"
	case row.ImageReference != "":
		return row.ImageReference
	}
	return uuidString(row.ImageID)
}
