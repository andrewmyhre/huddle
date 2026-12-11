package kube

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// preferredWeight is the weight of every preferred node term (IMM-3205).
const preferredWeight = 100

// ParsePreferredNodes reads the preferred node affinity setting (IMM-3205):
// terms separated by ";", each `key Operator v1,v2`. The operators are In and
// NotIn (values required) and Exists and DoesNotExist (no values). Each term
// becomes one PREFERRED scheduling term of weight 100: the scheduler favours
// matching nodes but still places the pod elsewhere when none fits, so a
// term never makes a pod unschedulable. Empty input returns nil. Any
// malformed term is an error, so a typo refuses startup instead of silently
// doing nothing.
func ParsePreferredNodes(s string) (*corev1.Affinity, error) {
	var terms []corev1.PreferredSchedulingTerm
	for _, raw := range strings.Split(s, ";") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		f := strings.Fields(raw)
		if len(f) < 2 || len(f) > 3 {
			return nil, fmt.Errorf("preferred node term %q: want `key Operator v1,v2`", raw)
		}
		if errs := validation.IsQualifiedName(f[0]); len(errs) > 0 {
			return nil, fmt.Errorf("preferred node term %q: key: %s", raw, strings.Join(errs, "; "))
		}
		req := corev1.NodeSelectorRequirement{Key: f[0], Operator: corev1.NodeSelectorOperator(f[1])}
		switch req.Operator {
		case corev1.NodeSelectorOpIn, corev1.NodeSelectorOpNotIn:
			if len(f) != 3 {
				return nil, fmt.Errorf("preferred node term %q: %s needs values", raw, f[1])
			}
			for _, v := range strings.Split(f[2], ",") {
				if v == "" {
					return nil, fmt.Errorf("preferred node term %q: empty value", raw)
				}
				if errs := validation.IsValidLabelValue(v); len(errs) > 0 {
					return nil, fmt.Errorf("preferred node term %q: value %q: %s", raw, v, strings.Join(errs, "; "))
				}
				req.Values = append(req.Values, v)
			}
		case corev1.NodeSelectorOpExists, corev1.NodeSelectorOpDoesNotExist:
			if len(f) != 2 {
				return nil, fmt.Errorf("preferred node term %q: %s takes no values", raw, f[1])
			}
		default:
			return nil, fmt.Errorf("preferred node term %q: operator %q is not In, NotIn, Exists or DoesNotExist", raw, f[1])
		}
		terms = append(terms, corev1.PreferredSchedulingTerm{
			Weight:     preferredWeight,
			Preference: corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{req}},
		})
	}
	if len(terms) == 0 {
		return nil, nil
	}
	return &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{PreferredDuringSchedulingIgnoredDuringExecution: terms}}, nil
}
