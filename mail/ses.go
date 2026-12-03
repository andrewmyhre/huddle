package mail

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
)

// regionPattern is an AWS region name: us-east-1, eu-central-1, us-gov-west-1.
var regionPattern = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+-[0-9]$`)

// ValidRegion reports whether s looks like an AWS region name.
func ValidRegion(s string) bool { return len(s) <= 25 && regionPattern.MatchString(s) }

// SESConfig is an AWS SES (v2 API) backend.
type SESConfig struct {
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	// Endpoint replaces the regional endpoint. Only tests set it, to a fake
	// HTTP server; the server package never does.
	Endpoint string
	// HTTPClient is the client the SDK uses; nil uses the SDK's default.
	HTTPClient *http.Client
}

type sesSender struct{ client *sesv2.Client }

func newSES(c SESConfig) (Sender, error) {
	if !ValidRegion(c.Region) {
		return nil, errors.New("the SES region is not an AWS region name such as us-east-1")
	}
	if c.AccessKeyID == "" || c.SecretAccessKey == "" {
		return nil, errors.New("the SES access key id and secret access key are both needed")
	}
	o := sesv2.Options{
		Region:      c.Region,
		Credentials: credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, ""),
		// SendEmail is not idempotent: a retry after an ambiguous failure can
		// deliver the message twice, so there is exactly one attempt.
		RetryMaxAttempts: 1,
	}
	if c.Endpoint != "" {
		o.BaseEndpoint = aws.String(c.Endpoint)
	}
	if c.HTTPClient != nil {
		o.HTTPClient = c.HTTPClient
	}
	return &sesSender{client: sesv2.New(o)}, nil
}

func (s *sesSender) Send(ctx context.Context, m Message) (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	body := &types.Body{}
	if m.Text != "" {
		body.Text = &types.Content{Data: aws.String(m.Text), Charset: aws.String("UTF-8")}
	}
	if m.HTML != "" {
		body.Html = &types.Content{Data: aws.String(m.HTML), Charset: aws.String("UTF-8")}
	}
	in := &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(m.From.String()),
		Destination:      &types.Destination{ToAddresses: m.To, CcAddresses: m.Cc},
		Content: &types.EmailContent{Simple: &types.Message{
			Subject: &types.Content{Data: aws.String(m.Subject), Charset: aws.String("UTF-8")},
			Body:    body,
		}},
	}
	for _, a := range m.Attachments {
		in.Content.Simple.Attachments = append(in.Content.Simple.Attachments, types.Attachment{
			FileName: aws.String(a.Filename), ContentType: aws.String(a.ContentType), RawContent: a.Data,
			ContentDisposition:      types.AttachmentContentDispositionAttachment,
			ContentTransferEncoding: types.AttachmentContentTransferEncodingBase64,
		})
	}
	if m.ReplyTo != "" {
		in.ReplyToAddresses = []string{m.ReplyTo}
	}
	out, err := s.client.SendEmail(ctx, in)
	if err != nil {
		return "", fmt.Errorf("SES: %w", err)
	}
	return aws.ToString(out.MessageId), nil
}
