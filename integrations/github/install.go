package github

import (
	"net/url"
	"strconv"
)

// InstallURLWithState is where an admin is sent to install the App, carrying
// the one-time state the setup callback must hand back (IMM-2981). GitHub
// returns state unchanged on the Setup URL.
func (a AppConfig) InstallURLWithState(state string) string {
	return a.InstallURL() + "?state=" + url.QueryEscape(state)
}

// ManageURL is the page on github.com where the account that installed the
// App uninstalls or configures it: the personal settings page for a user, the
// organization's settings page for an organization.
func ManageURL(accountType, login string, installationID int64) string {
	id := strconv.FormatInt(installationID, 10)
	if accountType == "Organization" && login != "" {
		return "https://github.com/organizations/" + url.PathEscape(login) + "/settings/installations/" + id
	}
	return "https://github.com/settings/installations/" + id
}
