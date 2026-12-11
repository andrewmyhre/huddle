// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package runtime

import (
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

// The most a harness image may ask for (IMM-2619). The agents namespace's
// LimitRange max (deploy/*/agents-namespace.yaml) must be at least these,
// or the pod create is refused.
const (
	MaxMemoryLimit = "8Gi"
	MaxCPULimit    = "4"
	// DefaultMemoryLimit is the kube driver's default memory limit, which an
	// image's memory request is checked against when the image sets no limit
	// of its own.
	DefaultMemoryLimit = "2Gi"
)

// Resources are the optional per-image overrides of a harness container's
// requests and limits (IMM-2619), as Kubernetes quantities ("4Gi", "1500m").
// An empty field keeps the driver's default for it. The local driver
// ignores it.
type Resources struct {
	MemoryLimit   string
	MemoryRequest string
	CPULimit      string
}

// IsZero reports whether r overrides nothing.
func (r Resources) IsZero() bool {
	return r == Resources{}
}

// quantity parses one field, which must be a positive quantity at most max.
func quantity(name, s, max string) (resource.Quantity, error) {
	q, err := resource.ParseQuantity(strings.TrimSpace(s))
	if err != nil {
		return q, fmt.Errorf("%s %q is not a Kubernetes quantity (for example 4Gi or 1500m)", name, s)
	}
	if q.Sign() <= 0 {
		return q, fmt.Errorf("%s %q must be more than zero", name, s)
	}
	if m := resource.MustParse(max); q.Cmp(m) > 0 {
		return q, fmt.Errorf("%s %q is over the most a harness may have, %s", name, s, max)
	}
	return q, nil
}

// Check validates r against the ceilings, and against the effective limit
// the request must fit under: the memory request may not exceed the memory
// limit, where an unset limit is defaultMemoryLimit. defaultMemoryLimit is
// the driver's default limit ("2Gi", IMM-2655).
func (r Resources) Check(defaultMemoryLimit string) error {
	var limit, request resource.Quantity
	var err error
	limit = resource.MustParse(defaultMemoryLimit)
	if r.MemoryLimit != "" {
		if limit, err = quantity("memory limit", r.MemoryLimit, MaxMemoryLimit); err != nil {
			return err
		}
	}
	if r.MemoryRequest != "" {
		if request, err = quantity("memory request", r.MemoryRequest, MaxMemoryLimit); err != nil {
			return err
		}
		if request.Cmp(limit) > 0 {
			return fmt.Errorf("memory request %q is over the memory limit %s", r.MemoryRequest, limit.String())
		}
	}
	if r.CPULimit != "" {
		if _, err = quantity("cpu limit", r.CPULimit, MaxCPULimit); err != nil {
			return err
		}
	}
	return nil
}

// IsOutOfMemory reports whether err is a harness exit status for a container
// the kernel killed for memory: the kube driver words it "kube: harness pod
// failed: OOMKilled exit 137" (IMM-2619). An init container killed for memory
// ("... failed: init harness-cli: OOMKilled exit 137", IMM-3142) is not: the
// agent never ran, so its memory limit is not the cause.
func IsOutOfMemory(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "OOMKilled") && !strings.Contains(s, "failed: init ")
}

// ErrInfraKilled marks a harness exit the cluster caused rather than the
// agent or a person (IMM-3202): the pod was evicted, its container was
// OOM-killed or SIGKILLed (exit 137) with no stop asked for, or the pod was
// deleted or its node lost. The session's conversation is untouched, so the
// session ends interrupted (resumable) instead of failed. The kube driver
// wraps its exit status with it and keeps the message.
var ErrInfraKilled = errors.New("the cluster stopped the harness")

// IsInfraKilled reports whether err is a harness exit status that the
// cluster caused (ErrInfraKilled).
func IsInfraKilled(err error) bool { return errors.Is(err, ErrInfraKilled) }

// ErrQuotaExceeded marks a launch the cluster refused for lack of quota
// (IMM-2438): the namespace's ResourceQuota has no room for another harness
// pod. It passes when a pod ends, so a caller waits and tries again rather
// than failing the session. The kube driver wraps the API's refusal with it
// and keeps the message.
var ErrQuotaExceeded = errors.New("the namespace's resource quota has no room for another harness pod")

// IsQuotaRefused reports whether err is a launch the cluster's quota refused:
// one the driver marked with ErrQuotaExceeded, or whose text is the API
// server's "exceeded quota" (a launch error that has been flattened to a
// string on the way, as the hub's wrapping of it once was).
func IsQuotaRefused(err error) bool {
	return err != nil && (errors.Is(err, ErrQuotaExceeded) || strings.Contains(err.Error(), "exceeded quota"))
}
