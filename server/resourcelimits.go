package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// Resource limits on a profile and a workflow step (IMM-3094). Both carry the
// same three optional Kubernetes quantities a harness image does (IMM-2619),
// checked by the same rule, runtime.Resources.Check.

// The kube driver's defaults for the fields an image leaves unset
// (harness/runtime/kube DefaultMemoryRequest, DefaultCPULimit; the memory limit
// is runtime.DefaultMemoryLimit): what an override is held to when the image
// sets nothing.
const (
	driverMemoryRequest = "512Mi"
	driverCPULimit      = "2"
)

// cleanResources trims the three fields and checks their form and the hard
// maximums (422 on a bad one). It does not hold the request to a limit the
// layer does not set: that depends on the layers it merges with, so a save
// checks it in checkResources and a launch in resolveLaunchResources.
// what names the owner in the message ("the profile's", "the step's").
func cleanResources(what, memoryLimit, memoryRequest, cpuLimit string) (runtime.Resources, error) {
	res := runtime.Resources{MemoryLimit: strings.TrimSpace(memoryLimit), MemoryRequest: strings.TrimSpace(memoryRequest), CPULimit: strings.TrimSpace(cpuLimit)}
	if err := res.Check(runtime.MaxMemoryLimit); err != nil {
		return runtime.Resources{}, huma.Error422UnprocessableEntity(what + " resources are invalid: " + err.Error())
	}
	return res, nil
}

// resourceText is res as the three nullable columns: an empty field is NULL.
func resourceText(res runtime.Resources) (memoryLimit, memoryRequest, cpuLimit pgtype.Text) {
	return textOrNull(res.MemoryLimit), textOrNull(res.MemoryRequest), textOrNull(res.CPULimit)
}

// resourcesOf is a row's three nullable columns as Resources.
func resourcesOf(memoryLimit, memoryRequest, cpuLimit pgtype.Text) runtime.Resources {
	return runtime.Resources{MemoryLimit: memoryLimit.String, MemoryRequest: memoryRequest.String, CPULimit: cpuLimit.String}
}

// overlayResources is base with every field that over sets: each field is
// resolved on its own, so a layer that sets only the memory limit leaves the
// layer below's memory request and cpu limit as they were.
func overlayResources(base, over runtime.Resources) runtime.Resources {
	if over.MemoryLimit != "" {
		base.MemoryLimit = over.MemoryLimit
	}
	if over.MemoryRequest != "" {
		base.MemoryRequest = over.MemoryRequest
	}
	if over.CPULimit != "" {
		base.CPULimit = over.CPULimit
	}
	return base
}

// resolveResources is the pod resources of a launch: the step's over the
// profile's over the image's (empty: the driver's default), field by field.
func resolveResources(image, profile, step runtime.Resources) runtime.Resources {
	return overlayResources(overlayResources(image, profile), step)
}

// quantityOf parses s, zero when it is empty or not a quantity.
func quantityOf(s string) resource.Quantity {
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return resource.Quantity{}
	}
	return q
}

// exceeds is whether quantity v is more than bound.
func exceeds(v, bound string) bool {
	if v == "" {
		return false
	}
	q, b := quantityOf(v), quantityOf(bound)
	return q.Cmp(b) > 0
}

// larger is the more of two quantities, as written; a on a tie or when b is empty.
func larger(a, b string) string {
	if b != "" && exceeds(b, a) {
		return b
	}
	return a
}

// withDriverDefaults is r with the kube driver's default in every field r
// leaves empty.
func withDriverDefaults(r runtime.Resources) runtime.Resources {
	if r.MemoryLimit == "" {
		r.MemoryLimit = runtime.DefaultMemoryLimit
	}
	if r.MemoryRequest == "" {
		r.MemoryRequest = driverMemoryRequest
	}
	if r.CPULimit == "" {
		r.CPULimit = driverCPULimit
	}
	return r
}

// overrideBounds is the most a profile or step may set, field by field: the
// larger of the image's value (the driver's default when the image sets none)
// and the install ceiling's (none when unset). With no ceiling an override can
// lower a field but not raise it.
func overrideBounds(image, ceiling runtime.Resources) runtime.Resources {
	base := withDriverDefaults(image)
	return runtime.Resources{
		MemoryLimit:   larger(base.MemoryLimit, ceiling.MemoryLimit),
		MemoryRequest: larger(base.MemoryRequest, ceiling.MemoryRequest),
		CPULimit:      larger(base.CPULimit, ceiling.CPULimit),
	}
}

// clampResources is over with each field above bounds replaced by the bound,
// and the names of the fields it changed.
func clampResources(over, bounds runtime.Resources) (runtime.Resources, []string) {
	var clamped []string
	for _, f := range []struct {
		name  string
		val   *string
		bound string
	}{{"memory_limit", &over.MemoryLimit, bounds.MemoryLimit}, {"memory_request", &over.MemoryRequest, bounds.MemoryRequest}, {"cpu_limit", &over.CPULimit, bounds.CPULimit}} {
		if exceeds(*f.val, f.bound) {
			clamped = append(clamped, fmt.Sprintf("%s %s to %s", f.name, *f.val, f.bound))
			*f.val = f.bound
		}
	}
	return over, clamped
}

// resolveLaunchResources is the pod resources of a launch, authoritative
// whatever was saved (a ceiling may have been lowered, an image changed, a row
// edited): the profile's and the step's values are each clamped to the larger
// of the image's and the install ceiling's, merged over the image's (the step
// over the profile), and then the merge is made valid. A memory request above
// the merged memory limit (a step's lower limit under its profile's request,
// say) is lowered to the limit, as the kube driver lowers a small cpu limit's
// request. clamped names every change, for the caller to log. An error is a
// merge Check still refuses (a malformed stored value): the launch is refused.
func resolveLaunchResources(image, profile, step, ceiling runtime.Resources) (res runtime.Resources, clamped []string, err error) {
	bounds := overrideBounds(image, ceiling)
	profile, c1 := clampResources(profile, bounds)
	step, c2 := clampResources(step, bounds)
	clamped = append(c1, c2...)
	res = resolveResources(image, profile, step)
	limit := res.MemoryLimit
	if limit == "" {
		limit = runtime.DefaultMemoryLimit
	}
	if exceeds(res.MemoryRequest, limit) {
		clamped = append(clamped, fmt.Sprintf("memory_request %s to the memory limit %s", res.MemoryRequest, limit))
		res.MemoryRequest = limit
	}
	if err := res.Check(runtime.DefaultMemoryLimit); err != nil {
		return runtime.Resources{}, clamped, err
	}
	return res, clamped, nil
}

// ResourceBounds reads what a save is held to: the image resources an
// override starts from (the stock image's) and the install ceiling.
type ResourceBounds func(ctx context.Context) (image, ceiling runtime.Resources, err error)

// checkResources is cleanResources and then the save-time rules: a field may
// not be above the larger of the image's value and the ceiling (422, saying
// the global Admin can raise the ceiling), and a memory request may not be
// above the layer's own memory limit or, when it sets none, the most a limit
// may be here. The layers a launch merges are not all known at a save (the
// image is the launch's, the step's profile may be a project's), so the merged
// result is checked again, and fixed, at launch.
func checkResources(ctx context.Context, bounds ResourceBounds, what, memoryLimit, memoryRequest, cpuLimit string) (runtime.Resources, error) {
	res, err := cleanResources(what, memoryLimit, memoryRequest, cpuLimit)
	if err != nil || res.IsZero() {
		return res, err
	}
	var image, ceiling runtime.Resources
	if bounds != nil {
		if image, ceiling, err = bounds(ctx); err != nil {
			return runtime.Resources{}, huma.Error503ServiceUnavailable("the resource ceiling could not be read, so the limits were not saved; try again")
		}
	}
	max := overrideBounds(image, ceiling)
	for _, f := range []struct{ name, val, bound string }{{"memory limit", res.MemoryLimit, max.MemoryLimit}, {"memory request", res.MemoryRequest, max.MemoryRequest}, {"cpu limit", res.CPULimit, max.CPULimit}} {
		if exceeds(f.val, f.bound) {
			return runtime.Resources{}, huma.Error422UnprocessableEntity(fmt.Sprintf("%s %s %q is over the most a profile or step may ask for on this install, %s. A global Admin can raise it in Settings > Images (Profile and step resource ceiling)", what, f.name, f.val, f.bound))
		}
	}
	limit := larger(max.MemoryLimit, "")
	if res.MemoryLimit != "" {
		limit = res.MemoryLimit
	}
	if exceeds(res.MemoryRequest, limit) {
		return runtime.Resources{}, huma.Error422UnprocessableEntity(fmt.Sprintf("%s memory request %q is over the memory limit %s", what, res.MemoryRequest, limit))
	}
	return res, nil
}
