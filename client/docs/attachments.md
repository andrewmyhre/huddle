# Attachments

A message can carry files of any type, by URL (IMM-2220). The server
fetches each one once, when it accepts the message, from an origin the
instance allows (`HUDDLE_ATTACHMENT_ORIGINS`), so a presigned URL need only
be valid until the send returns. Its query string and fragment are never
stored or shown.

```go
req, err := client.NewMessage().
	WithMessage("What is wrong in this screenshot and these logs?").
	WithImage("https://files.example.com/shot.png?X-Amz-Signature=...").
	WithAttachment("https://files.example.com/logs.zip", "application/zip", "logs.zip").
	Build()
```

`WithAttachment(url, mediaType, name)` takes an optional media type and
file name (`""` for none); `WithImage(url)` is `WithAttachment` with
neither, since the server sniffs an image's type. A hand-built
`SendMessageRequest` sets `Attachments []Attachment` instead. Each works for
a new session and for `ForSession`.

What the agent gets depends on the type:

- An image (PNG, JPEG, WebP, GIF) or a PDF goes to the model as a content
  block, when the session's model takes them (detected per model, docs/sessions.md), its
  harness lists the type in its `Hello` (`Capabilities.InlineMediaTypes`),
  and it is at most 3,750,000 bytes.
- Anything else, and an image or PDF that cannot go inline, is written as a
  file into the session's working directory, under
  `attachments/<prompt id>/`, and the message gets a note naming it, so the
  agent can read it with its tools.

A message with attachments is never folded into a running turn: it runs as
a turn of its own. The answer's `Message.Attachments` (a
`[]MessageAttachment`) shows each one as fetched: its URL without the query
string, its name, its types and its size. The server answers 422 for an
origin it does not allow (and never fetches it), for more than 20
attachments, more than 20 MiB each or 32 MiB in all, and for a media type
that disagrees with an image's or a PDF's bytes; for inline attachments
over 20 MiB in one message; and on an unattended session, for any
attachment that would be a file, since its agent has no tools to read one.
It answers 409 while the session keeps more than 64 MiB of attachments for
its queued messages (send again once they have gone), and 502 when the
file's host cannot be reached, times out or answers with a server error,
which is transient, so retry it; a host that answers 4xx is a 422.
[docs/sessions.md](../../docs/sessions.md), *Attachments*, has
the rest.

