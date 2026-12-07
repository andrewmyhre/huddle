package server

import (
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// Resource limits on a profile and a workflow step (IMM-3094). Both carry the
// same three optional Kubernetes quantities a harness image does (IMM-2619),
// checked by the same rule, runtime.Resources.Check.

// cleanResources trims the three fields and checks them (422 on a bad one).
// what names the owner in the message ("the profile's", "the step's").
func cleanResources(what, memoryLimit, memoryRequest, cpuLimit string) (runtime.Resources, error) {
	res := runtime.Resources{MemoryLimit: strings.TrimSpace(memoryLimit), MemoryRequest: strings.TrimSpace(memoryRequest), CPULimit: strings.TrimSpace(cpuLimit)}
	if err := res.Check(runtime.DefaultMemoryLimit); err != nil {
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
