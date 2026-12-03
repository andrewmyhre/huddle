# Release notes

A paragraph with **bold**, *italic*, ~~strikethrough~~ and `code`.
Autolink: https://example.com/docs and [external](https://example.org/a?b=1).

## Relative links

- [Sibling page](other.md)
- [Deeper](sub/page.md#part)
- [Parent folder](../up.md)
- [Climb out](../../../api/v1/me)
- [Encoded climb](%2e%2e/%2e%2e/%2e%2e/api/v1/me)
- [Anchor](#release-notes)
- ![Diagram](img/diagram.png)

## Escapes that must not work

- [App API](/api/v1/me)
- [Protocol relative](//evil.example/x)
- [Script](javascript:alert(1))
- [Data](data:text/html;base64,PHNjcmlwdD4=)
- ![Tracker](/api/v1/me)

## Table

| Name | Done |
|:-----|-----:|
| one  | yes  |
| two  | no   |

## Tasks

- [x] shipped
- [ ] pending

```go
fmt.Println("hi <b>")
```

> quoted

<details><summary>More</summary>Inside <script>alert(1)</script></details>
