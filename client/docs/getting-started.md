# Getting started

## Install

```go
import "github.com/andrewmyhre/huddle/client"
```

The repo is private. Before `go get`, set `GOPRIVATE=github.com/andrewmyhre/*` and give git your GitHub credentials (SSH or a token).

The package uses only the standard library, so you can vendor it into another project. The optional `client/zaplog` subpackage, which adapts a zap logger, is the one part that needs zap (see [Logging](logging.md)).

## Connect

`client.New(baseURL, httpClient, opts...)` returns a `*Client`. A nil `httpClient` uses `http.DefaultClient`; give it a timeout of your own. Each `client.Option` configures the client once, in `New`.

A program other than the browser authenticates with an API token (see [docs/project-tokens.md](../../docs/project-tokens.md)). There are three kinds: a project token reaches one project, an organization token every project of one organization, and an install token only the install-wide operator reads (no project, session or file). A fourth, a personal token (IMM-2871, minted on `/account`), acts as its user: it reads sessions and sends messages in every project that user can reach, as that user, and nothing else. A person mints each in the UI; the secret is shown once. `WithToken` sends it as `Authorization: Bearer hgo_...` on every request, `Watch`'s and `WaitForReply`'s polls included, and the server then ignores any session cookie. The client never puts the token in an error, and formatting a `Client` prints only its base URL and whether it holds a token.

```go
c := client.New("https://huddle-go.example.com", &http.Client{Timeout: time.Minute},
	client.WithToken(os.Getenv("HUDDLE_TOKEN")))
```

The other options:

- `WithHost(host)` sets the request's Host, for reaching an ingress by IP: `client.New("http://203.0.113.10:30080", hc, client.WithHost("huddle.example.com"), ...)`. It changes the Host header only; a TLS server name still follows the URL.
- `WithHeader(key, value)` adds a header to every request, for example, if your install sits behind an access proxy, the headers that proxy requires: `client.WithHeader("X-Proxy-Client-Id", id), client.WithHeader("X-Proxy-Client-Secret", secret)`. A second value for the same key is added, not replaced. An `Authorization` set this way is replaced when `WithToken` is set too, and `Host` is not a header here (use `WithHost`). Like the token, header values never appear in an error.
- `WithOrganization(org)` sends the `Huddle-Organization` header (`client.OrganizationHeader`), an organization's id or slug, on every request, so project slugs are resolved in that organization. See [Organizations](#organizations).
- `WithLogger(l)` logs the harness events the client reads, and its failed requests, to a `*slog.Logger` (see [Logging](logging.md)).

An error from the API comes back as `*client.APIError`, with the HTTP `Status`, the server's `Detail` and any field `Errors` (each an `ErrorDetail` with its `Location` and `Message`). Its `Error()` prints them together, for example `validation failed: body.model: expected length >= 1`. [Errors](errors.md) lists every error and status code.

## Organizations

`WithOrganization` is for a signed-in user who can reach several organizations, here through an `*http.Client` whose cookie jar holds the `huddle_session` cookie:

```go
base := "https://huddle-go.example.com"
jar, _ := cookiejar.New(nil)
u, _ := url.Parse(base)
jar.SetCookies(u, []*http.Cookie{{Name: "huddle_session", Value: os.Getenv("HUDDLE_SESSION")}})
c := client.New(base, &http.Client{Jar: jar, Timeout: time.Minute},
	client.WithOrganization("acme"))
providers, err := c.ListProjectProviders(context.Background(), "web") // acme's web
```

This is `ExampleWithOrganization` in `client/example_test.go`, which `go vet ./client` compiles.

A project token or an organization token does not need it: its slugs already resolve in its own organization. Do not pair it with `WithToken`. The header is applied first, so a token sending another organization has its slug resolved to that organization's project, which it cannot reach, and a call that worked becomes a 403.

## Projects and providers

Every method that takes a project accepts its **slug** or its id. A slug is unique within an organization, not across the instance, so the server resolves it in one organization: the one `WithOrganization` names, else a project token's own project's, else a signed-in user's only one. A signed-in caller who names no organization and does not have exactly one gets a 400 `*client.APIError` for a slug; an id always works. With `WithOrganization`, an id outside that organization is treated as a project that does not exist: a 403 (a 404 if you hold the permission globally). See [docs/project-tokens.md](../../docs/project-tokens.md) and [docs/organizations.md](../../docs/organizations.md) for the rules. A program that keeps a project reference should keep the id. Each `Project` also carries its `OrganizationID` and `OrganizationSlug`. `ListProjects` returns the projects you can read, sorted by slug. Called with a project token, it returns just the token's own project, which is how a token-only client finds its slug. A token's list leaves out `created_by`, so `CreatedBy` is empty there.

`ListProjectProviders` says what a session in the project may use: every provider it may use (all of them when the project is not restricted), by id and name, sorted by name, each with the model ids allowed there, and the project's default while it is still allowed. A provider the project may use no model of is left out. `Models` is always exactly what may be used, and a new session refuses any other model: the provider's allowed models narrowed by the project, or, when neither limits them (nobody has set its allowed models and the project does not narrow them), the models the provider's upstream lists. An empty `Models` list means that upstream could not be listed right now (it was down, or did not answer in time), so no model can be used on the provider until it can, and a create on it answers 503. The list is what the project is allowed to use, not a check that each provider is set up, so a provider with a missing credential or base URL is still listed and fails at create. It needs the same permission as starting a session, so a project token can call it for its own project:

```go
projects, err := c.ListProjects(ctx)
if err != nil {
	return err
}
p := projects[0] // a project token sees exactly one; an organization token sees its organization's
fmt.Println(p.Slug, p.ID)

choices, err := c.ListProjectProviders(ctx, p.Slug)
if err != nil {
	return err
}
for _, pc := range choices.Providers {
	if len(pc.Models) == 0 {
		fmt.Println(pc.Name, pc.ID, "cannot list its models right now; try again later")
		continue
	}
	fmt.Println(pc.Name, pc.ID, pc.Models)
}
if d := choices.DefaultProvider; d != nil {
	fmt.Println("default:", d.Name, d.ID, d.Model)
}
```

One `Provider` type stands for a provider everywhere (IMM-2204), and which fields are set depends on where it comes from: in a listing `ID`, `Name` and `Models`; as a default (`Project.DefaultProvider`, `ProjectProviders.DefaultProvider`) `ID` and `Model`, with `Name` where the providers list names it; on a request, the provider and model to use (see [Sending messages](sending-messages.md#start-a-session)). `Project.DefaultProvider` has an empty `ID` once its provider has been deleted.

## A first message

```go
sent, err := c.SendMessage(ctx, project, client.SendMessageRequest{Message: "Summarise yesterday's standup notes."})
if err != nil {
	return err
}
m, err := c.WaitForReply(ctx, project, sent.SessionID, sent.PromptID)
if err != nil {
	return err // *TurnFailedError, *SessionEndedError, ctx's or an API error
}
fmt.Println(m.Reply)
```

With no `Provider`, the session uses the project's default provider and model. `SendMessage` answers at once with the session id and the message's prompt id, and `WaitForReply` waits for the turn that answers it. [Sending messages](sending-messages.md) and [Waiting and watching](waiting-and-watching.md) have the rest.

## Nothing blocks on the agent

Every call but `WaitForReply` and `Watch` returns as soon as the server has answered, and none of the others waits for the agent to answer. `StopSession`'s answer waits for the harness to stop, not for a reply.

| call | returns |
|---|---|
| `ListProjects` | the projects you can read, sorted by slug (a project token: its own; an organization token: its organization's; an install token is refused) |
| `ListProjectProviders` | the providers and models a project may use, and its default |
| `SendMessage` | the stored message, its `PromptID` and `SessionID`. `Queued` is true until the agent takes it in (see [Sending messages](sending-messages.md#send-to-a-session)). A new session also comes back as `Session`, `running` |
| `SendStructured[T]` | `SendMessage`'s answer, as a `*StructuredResponse[T]` (see [Structured replies](structured-output.md)) |
| `WaitForReply` | waits: the message once its turn has completed, with the agent's answer in `Reply` |
| `GetSession` | the session, its messages and, while it runs, the live agent tree |
| `GetSessionSince` | the same with only the messages from a prompt id on (IMM-2456) |
| `ListSessions` | a page of the project's sessions, newest first |
| `ListActivity` | the sessions of the projects where the caller reads sessions (see [Sending messages](sending-messages.md#list-the-sessions-of-the-projects-you-read)) |
| `Watch`, `SendMessageResponse.Watch` | waits: delivers the events to typed handlers until the session ends, a handler stops it, or (on a response) the message's turn completes |
| `WatchAsync`, `SendMessageResponse.WatchAsync`, `StructuredResponse.WatchReplyAsync` | at once: a `*Watcher` running the watch in its own goroutine |
| `ListEvents` | one page of the stored events after a sequence number |
| `Stream` | deprecated: use `Watch`. A channel of events that closes on any error without saying why |
| `StopSession` | waits for the harness to stop, then returns the session |
| `DeleteSession`, `DeleteSessions`, `CountSessions` | waits for a session in flight on the serving server to stop, then deletes it (or up to 100 by status) |

The agent's reply arrives as **events** while the turn runs. You read them with `Watch` (or page `ListEvents` yourself) to follow its text, tool calls and sub-agents as they happen. Each message you send has a `PromptID`, and the turn that answers it carries the same id. Once the turn has succeeded the server also stores the answer on the message (IMM-2212), so `WaitForReply` gives you `Reply`, and with a structured message its value, with no event reading.
