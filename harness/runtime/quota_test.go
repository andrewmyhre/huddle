package runtime

import (
	"errors"
	"testing"
)

func TestQuotaUnsatisfiable(t *testing.T) {
	for name, tc := range map[string]struct {
		msg  string
		want bool
	}{
		"room later":     {`pods "h" is forbidden: exceeded quota: harness, requested: pods=1,requests.cpu=250m,requests.memory=512Mi, used: pods=10,requests.cpu=2500m,requests.memory=5Gi, limited: pods=10,requests.cpu=2500m,requests.memory=5Gi`, false},
		"memory too big": {`pods "h" is forbidden: exceeded quota: harness, requested: pods=1,requests.memory=6Gi, used: pods=0,requests.memory=0, limited: pods=10,requests.memory=5Gi`, true},
		"cpu too big":    {`pods "h" is forbidden: exceeded quota: harness, requested: requests.cpu=4, used: requests.cpu=0, limited: requests.cpu=2500m`, true},
		"equal to limit": {`exceeded quota: harness, requested: pods=1, used: pods=0, limited: pods=1`, false},
		"unparseable":    {`exceeded quota: harness, who knows`, false},
		"not a quota":    {`connection refused`, false},
		"requested only": {`exceeded quota: harness, requested: pods=1`, false},
	} {
		why, ok := QuotaUnsatisfiable(errors.New(tc.msg))
		if ok != tc.want {
			t.Errorf("%s: unsatisfiable = %v (%q), want %v", name, ok, why, tc.want)
		}
		if ok && why == "" {
			t.Errorf("%s: no reason given", name)
		}
	}
	if _, ok := QuotaUnsatisfiable(nil); ok {
		t.Error("nil error is unsatisfiable")
	}
}
