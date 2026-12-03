package server

// browseSafeRules are the Bash rules for the browser image's free verbs
// (IMM-2921, epic IMM-2919): reading and navigating. The install tier holds
// them by default (migration 000072_browse_install_rules.sql). `browse press`,
// `fill` and `select` are left out on purpose, so they prompt.
//
// No special gate is needed for them: each is an ordinary rule that
// validateAlwaysAllow stores (a prefix rule names a subcommand, an exact one
// has no wildcard) and the harness's ruleMatches matches for one simple
// command only. server/testdata/rule_gate.json pins both sides.
var browseSafeRules = []string{
	"/opt/huddle-browser/browse open:*",
	"/opt/huddle-browser/browse back",
	"/opt/huddle-browser/browse scroll:*",
	"/opt/huddle-browser/browse go:*",
	"/opt/huddle-browser/browse search:*",
	"/opt/huddle-browser/browse snapshot",
	"/opt/huddle-browser/browse text",
	"/opt/huddle-browser/browse screenshot:*",
}
