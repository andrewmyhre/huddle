package server

import (
	"fmt"
	"html"
	"strings"
	"unicode/utf8"
)

// The invitation email (IMM-2690). It tells the invitee who invited them,
// where, with which role, and where to sign in. It holds no token: an
// invitation is matched at sign-in by the Google account's verified email, so
// the link is only the instance's address.

// InvitationEmail is what the message says.
type InvitationEmail struct {
	// Inviter is the inviter's display name; empty reads "Someone".
	Inviter string
	// Organization is the organization's name; Project the project's name, or
	// "" for a role in the whole organization.
	Organization string
	Project      string
	Role         string
	// Email is the invited address, which the message tells the person to
	// sign in with.
	Email string
	// SignInURL is the instance's public address.
	SignInURL string
}

// cleanLine makes a person-chosen value safe in a header and on one line:
// control characters (a line break included) become spaces, and a very long
// name is cut.
func cleanLine(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return ' '
		}
		return r
	}, s)), " ")
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100]) + "..."
	}
	return s
}

// Render returns the subject, the plain text and the HTML of the message.
// Every interpolated value is escaped in the HTML and stripped of line
// breaks everywhere.
func (m InvitationEmail) Render() (subject, text, htmlBody string) {
	inviter := cleanLine(m.Inviter)
	if inviter == "" {
		inviter = "Someone"
	}
	org, project, role, email, link := cleanLine(m.Organization), cleanLine(m.Project), cleanLine(m.Role), cleanLine(m.Email), cleanLine(m.SignInURL)
	place := fmt.Sprintf("the organization %s", org)
	placeHTML := "the organization <strong>" + html.EscapeString(org) + "</strong>"
	if project != "" {
		place = fmt.Sprintf("the project %s in the organization %s", project, org)
		placeHTML = "the project <strong>" + html.EscapeString(project) + "</strong> in the organization <strong>" + html.EscapeString(org) + "</strong>"
	}
	subject = fmt.Sprintf("%s invited you to Huddle", inviter)
	text = fmt.Sprintf("%s invited you to %s on Huddle, with the role %s.\n\nSign in at %s with Google, using this address: %s\n\nThere is nothing to accept and no code to enter: signing in with that Google account gives you the role. The invitation expires after 14 days.\n",
		inviter, place, role, link, email)
	htmlBody = "<p>" + html.EscapeString(inviter) + " invited you to " + placeHTML + " on Huddle, with the role <strong>" + html.EscapeString(role) + "</strong>.</p>\n" +
		"<p><a href=\"" + html.EscapeString(link) + "\">Sign in to Huddle</a> with Google, using this address: <strong>" + html.EscapeString(email) + "</strong></p>\n" +
		"<p>There is nothing to accept and no code to enter: signing in with that Google account gives you the role. The invitation expires after 14 days.</p>\n"
	return subject, text, htmlBody
}
