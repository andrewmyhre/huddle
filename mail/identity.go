package mail

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Identity is how an organization's sender address is chosen (IMM-2753). With
// no Domain every message comes From Address. With a Domain the organization
// controls, a message may come from a local part built from Template, by
// default {project}.{org}, at that domain, so a recipient sees which project
// wrote.
type Identity struct {
	// Address is the fallback From address, and what a test send uses.
	Address string
	// Domain is a domain the organization controls, or "".
	Domain string
	// Template is the local part, using {project} and {org}; "" means
	// DefaultTemplate. Only meaningful with a Domain.
	Template string
}

// DefaultTemplate is the local part used when a Domain has no Template.
const DefaultTemplate = "{project}.{org}"

// MaxLocalPart is the longest local part an address may have (RFC 5321).
const MaxLocalPart = 64

var (
	templateChars = regexp.MustCompile(`^[a-z0-9._+{}-]+$`)
	placeholder   = regexp.MustCompile(`\{[^{}]*\}`)
	domainName    = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	slugName      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
)

// ValidDomain reports whether s is a lower-case DNS name with at least two
// labels.
func ValidDomain(s string) bool { return len(s) <= 253 && domainName.MatchString(s) }

// Validate reports why i cannot be used, or nil. It renders the template once
// with one-letter slugs, so a template that can never make an address (a
// leading, trailing or doubled dot) is refused here and not on an agent's
// first send. A template that only overflows MaxLocalPart for some long
// project and organization names is allowed: AddressFor falls back to Address
// for those.
func (i Identity) Validate() error {
	if _, err := bareAddress("the sender address", i.Address); err != nil {
		return err
	}
	if i.Domain == "" {
		if i.Template != "" {
			return invalid("an address template needs a sender domain")
		}
		return nil
	}
	if !ValidDomain(i.Domain) {
		return invalid("the sender domain is not a lower-case domain name")
	}
	tpl := i.Template
	if tpl == "" {
		tpl = DefaultTemplate
	}
	if !templateChars.MatchString(tpl) || len(tpl) > MaxLocalPart {
		return invalid("the address template may use lower-case letters, digits and . _ + - and the placeholders {project} and {org}, in at most %d bytes", MaxLocalPart)
	}
	for _, p := range placeholder.FindAllString(tpl, -1) {
		if p != "{project}" && p != "{org}" {
			return invalid("the address template has an unknown placeholder %s: use {project} and {org}", p)
		}
	}
	if strings.ContainsAny(strings.NewReplacer("{project}", "", "{org}", "").Replace(tpl), "{}") {
		return invalid("the address template has an unmatched brace")
	}
	if !strings.Contains(tpl, "{project}") {
		return invalid("the address template must include {project}, or every project would send as the same address")
	}
	if _, err := i.render("p", "o"); err != nil {
		return invalid("the address template does not make a valid address: %v", err)
	}
	return nil
}

// AddressFor is the From address for a project of an organization, by their
// slugs: the template at the domain when there is a Domain, else Address. A
// pair of names too long for the template to fit MaxLocalPart sends from
// Address too, rather than failing: the organization's own address is always
// a sender it chose.
func (i Identity) AddressFor(projectSlug, orgSlug string) (string, error) {
	if i.Domain == "" {
		return i.Address, nil
	}
	if !slugName.MatchString(projectSlug) || !slugName.MatchString(orgSlug) {
		return "", invalid("a project or organization name is not a slug")
	}
	a, err := i.render(projectSlug, orgSlug)
	if errors.Is(err, errTooLong) {
		return i.Address, nil
	}
	return a, err
}

var errTooLong = errors.New("the local part is too long")

// render makes the address of the template at the domain.
func (i Identity) render(projectSlug, orgSlug string) (string, error) {
	tpl := i.Template
	if tpl == "" {
		tpl = DefaultTemplate
	}
	local := strings.NewReplacer("{project}", projectSlug, "{org}", orgSlug).Replace(tpl)
	if len(local) > MaxLocalPart {
		return "", errTooLong
	}
	// A leading, trailing or doubled dot is refused by bareAddress.
	a := fmt.Sprintf("%s@%s", local, i.Domain)
	if _, err := bareAddress("the sender address", a); err != nil {
		return "", err
	}
	return a, nil
}
