package runtime

import (
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

// quotaRefusal pulls the three lists out of the API server's refusal of a pod
// for a ResourceQuota, which reads, for example,
//
//	exceeded quota: harness, requested: pods=1,requests.cpu=250m, used: pods=10, limited: pods=10
var quotaLists = regexp.MustCompile(`(requested|used|limited): ([^ ]+?)(?:,? (?:requested|used|limited):|$)`)

// QuotaUnsatisfiable reports whether err is a quota refusal that waiting
// cannot cure (IMM-2438): the pod asks for more of a resource than the quota
// allows at all (requested above limited), so no pod ending would make room.
// why names the resource. A refusal whose lists do not parse is not
// unsatisfiable: waiting is the safe reading.
func QuotaUnsatisfiable(err error) (why string, ok bool) {
	if err == nil {
		return "", false
	}
	msg := err.Error()
	i := strings.Index(msg, "exceeded quota")
	if i < 0 {
		return "", false
	}
	lists := map[string]map[string]resource.Quantity{}
	for _, m := range quotaLists.FindAllStringSubmatch(msg[i:], -1) {
		lists[m[1]] = parseQuotaList(m[2])
	}
	req, lim := lists["requested"], lists["limited"]
	for name, r := range req {
		if l, ok := lim[name]; ok && r.Cmp(l) > 0 {
			return fmt.Sprintf("the pod asks for %s=%s and the quota allows %s=%s at most", name, r.String(), name, l.String()), true
		}
	}
	return "", false
}

// parseQuotaList is "a=1,b=250m" as quantities; an entry that is not one is
// left out.
func parseQuotaList(s string) map[string]resource.Quantity {
	out := map[string]resource.Quantity{}
	for _, kv := range strings.Split(strings.TrimRight(s, ","), ",") {
		name, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		q, err := resource.ParseQuantity(val)
		if err != nil {
			continue
		}
		out[name] = q
	}
	return out
}
