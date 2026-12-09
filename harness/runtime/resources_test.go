package runtime

import (
	"errors"
	"strings"
	"testing"
)

func TestResourcesCheck(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		r       Resources
		wantErr string
	}{
		"none":                         {Resources{}, ""},
		"all at the ceiling":           {Resources{MemoryLimit: "8Gi", MemoryRequest: "8Gi", CPULimit: "4"}, ""},
		"millicores":                   {Resources{CPULimit: "1500m"}, ""},
		"decimal SI":                   {Resources{MemoryLimit: "4G"}, ""},
		"padded":                       {Resources{MemoryLimit: " 4Gi "}, ""},
		"request equal to the default": {Resources{MemoryRequest: "2Gi"}, ""},
		"not a quantity":               {Resources{MemoryLimit: "lots"}, "not a Kubernetes quantity"},
		"zero":                         {Resources{CPULimit: "0"}, "more than zero"},
		"negative":                     {Resources{MemoryRequest: "-1Gi"}, "more than zero"},
		"memory over":                  {Resources{MemoryLimit: "8193Mi"}, "over the most"},
		"cpu over":                     {Resources{CPULimit: "4001m"}, "over the most"},
		"request over limit":           {Resources{MemoryLimit: "1Gi", MemoryRequest: "1025Mi"}, "over the memory limit"},
		"request over default limit":   {Resources{MemoryRequest: "2049Mi"}, "over the memory limit"},
	} {
		err := tc.r.Check(DefaultMemoryLimit)
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%s: %v, want ok", name, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: %v, want %q", name, err, tc.wantErr)
		}
	}
}

func TestIsOutOfMemory(t *testing.T) {
	t.Parallel()
	if !IsOutOfMemory(errors.New("kube: harness pod failed: OOMKilled exit 137")) {
		t.Error("an OOMKilled exit is not out of memory")
	}
	if IsOutOfMemory(nil) || IsOutOfMemory(errors.New("kube: harness pod failed: Error exit 1")) {
		t.Error("a non-OOM exit is out of memory")
	}
	// IMM-3142: the init container's OOM is not the agent running out of memory.
	if IsOutOfMemory(errors.New("kube: harness pod failed: init harness-cli: OOMKilled exit 137")) {
		t.Error("an init container OOM is classified as the agent's")
	}
}
