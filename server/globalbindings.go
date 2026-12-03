package server

import (
	"github.com/andrewmyhre/huddle/db"
	"go.uber.org/zap"
)

// WarnGlobalBindings logs, once at startup, every stored global binding of a
// role other than Admin (IMM-2254). db.AuthorizeIn grants through the global
// domain only for Admin, so each of these grants nothing; no route writes
// one, so it was made by hand in casbin_rule. They are logged, not deleted.
// A failure to read is logged and otherwise ignored: it is advice, not a
// reason to refuse to start.
func WarnGlobalBindings(e *db.Enforcer, log *zap.Logger) {
	rows, err := db.GlobalBindingsOfOtherRoles(e)
	if err != nil {
		log.Warn("could not check the global role bindings", zap.Error(err))
		return
	}
	for _, r := range rows {
		log.Warn("a global binding of a role other than Admin grants nothing; bind it in an organization or remove it from casbin_rule",
			zap.String("subject", r.Subject), zap.String("role", r.Role))
	}
}
