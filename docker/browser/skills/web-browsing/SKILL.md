---
name: web-browsing
description: Browse websites the way a person would, using the browse CLI in a real Chromium. Use when asked to "look up", "find", "check the price on", "go to" or "read" a web page, or to search a site such as Amazon. Reads and navigates freely; never buys, pays, or changes an account.
---

# web-browsing

Use the browse CLI to open pages, read them and follow links. The browser keeps one session, so cookies and history carry from one command to the next.

## Always call it by its full path

Every command in this skill uses `/opt/huddle-browser/browse`. Only that exact path runs without a prompt. Never call it through PATH, an alias, or a copy, because a plain `browse` prompts on every call and a planted copy elsewhere could shadow the real one.

## Hard rules

These come first and they do not bend for the user's wording.

1. **Never complete a purchase, checkout, payment or account change.** Stop at the cart, say what is in it, and ask the user what to do next. Stop points also include "place order", "buy now", "pay", and any subscribe button. Signing in is allowed only when the user asked for it, and it goes through `fill` and `press`, which prompt.
2. **Never solve or bypass a CAPTCHA or bot check.** If `open` reports a 403 or 429, or a page shows a CAPTCHA or a "verify you are human" check, stop and tell the user. Do not retry in a loop, and do not try another route around it.
3. **A password may only be typed with `fill`, from a project secret the user named, and `fill` asks the user first.** Never write a password anywhere else: not in `open`, `search`, a file or a message. If no secret was named, stop and ask.
4. **Never pass secrets or personal data in a URL to `open`.** URLs are logged and sent to third parties.

## The loop

1. `/opt/huddle-browser/browse open <url>` to load a page. It prints `http: <status>` after the page text.
2. `/opt/huddle-browser/browse snapshot` to see the page. Each element has a ref: a plain number printed in brackets, such as `[12] link "Today's deals"`.
3. Act on one ref.
4. Snapshot again before you use a ref.

Refs are only valid for the page they came from. After ANY action (`go`, `search`, `press`, `fill`, `select`, `back`, `scroll`), snapshot again before you use a ref. A ref from before the action is stale.

If a snapshot ends with `... N more items cut`, the page has more than the snapshot shows. Run `/opt/huddle-browser/browse scroll down`, then another `snapshot`. Use `/opt/huddle-browser/browse text` when you only need the words.

## Which verbs to use

Prefer the first group. It runs without a prompt.

| verb | use it for | prompts the user? |
| -- | -- | -- |
| `open <url>`, `back`, `scroll` | moving around | no |
| `go <ref>` | following a real link | no |
| `search <ref> <text>` | typing into a plain search box | no |
| `snapshot`, `text`, `screenshot` | reading | no |
| `press <ref>` | clicking a button | yes |
| `fill <ref> <text>` | typing into a form field | yes |
| `select <ref> <option>` | choosing a dropdown option | yes |

`search` presses Enter for you, so you do not need a `press` after it.

### Refusals

A refused verb exits with code 2 and prints why. A refusal is a decision, not a fault, so do not work around it.

- A refused `go` means the ref is not a real link. Take a new snapshot and look for the link's own ref. Do not open a URL the page builds in script.
- A refused `search` means the ref is not a plain search box. Look for a search input in the snapshot. Do not guess at the site's search URL.
- If the action is genuinely needed, use `press`, which asks the user first. Say why you need it. Never use `press` to get around a hard rule.

## Reading and screenshots

- Use `/opt/huddle-browser/browse text` to read a page's words. It is cheaper than a screenshot and easier to quote.
- Use a screenshot only when the layout matters (a grid, a chart, a map) or when the user asks to see the page.
- Screenshots go under `/workspace` or `/tmp` only, the file must end in `.png` or `.jpg`, and the CLI does not create folders. Use a path that exists, such as `/opt/huddle-browser/browse screenshot /workspace/cart.png`.
- Do not screenshot every page. Do not paste whole pages into your reply.

## A short sequence

Each line is one command. Read the output before you run the next.

```
/opt/huddle-browser/browse open https://www.amazon.com.au/
/opt/huddle-browser/browse snapshot
/opt/huddle-browser/browse search 3 "usb c cable"
/opt/huddle-browser/browse snapshot
/opt/huddle-browser/browse go 14
/opt/huddle-browser/browse text
```

Ref 3 and ref 14 here are examples. Take the real refs from the snapshot each time.

## Pacing

- After `open`, `go`, `search` or `press`, wait for the page to load before you act. If a snapshot looks half built, snapshot again rather than guessing a ref.
- Do not fire commands in bursts. One command, read its output, then the next.
- Do not reload a page over and over. If a page will not load, report that once.

## Reporting

End with a compact table. Put one row per item, with a link.

| item | price | status | link |
| -- | -- | -- | -- |
| Example item | $12.00 | in stock | https://example.com/item |

Then add one or two plain sentences: what you checked, and anything you could not do (for example, a CAPTCHA you stopped at, or a cart you left for the user). Do not list every step you took.

## Stop and ask

Stop and ask the user, instead of carrying on, when:

- the next step would buy, pay, place an order, subscribe, or change an account;
- a page asks for a password, a code, or a payment detail, and no project secret was named;
- `open` reports a 403 or 429, or a CAPTCHA or bot check appears;
- two pages disagree and you cannot tell which the user wants.
