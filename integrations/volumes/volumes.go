// Package volumes is the generic project volumes integration kind (IMM-3029,
// epic IMM-3023). A project manager adds named volumes to a project; each is
// a PersistentVolumeClaim of a storage class the operator allows, mounted in
// the project's sessions at /mnt/<name>. Nothing here names a storage
// backend: Longhorn, EBS, EFS or any class the cluster offers works.
//
// Levels. Global (deploy config, HUDDLE_INTEGRATION_VOLUMES_CONFIG): whether
// the kind is on, the allowed classes (each with an access mode and a largest
// size) and a total cap per organization. Project: the named volumes. No org
// or user config; an organization installs the kind with an empty config to
// turn it on for its projects.
//
// Where the volumes live. The project's config row
// (project_integration_configs.config) holds both lists: "volumes", the ones
// mounted now, and "retained", the ones removed but kept. Removing a volume
// moves it to "retained": its claim and data stay (owner decision: data is
// kept until the project is deleted, IMM-3030), it still counts toward the
// organization cap, and re-adding the name with the same size and class
// reattaches the same claim. "retained" is a server-set (readOnly) property,
// so a request cannot write it and a save never loses it. Storing it in the
// same JSON needs no table: it is read and written in the one transaction
// that already holds the organization lock, it cascades with the project, and
// the cap is a sum over the organization's project configs of this kind.
//
// Where the rules run. The framework's save calls GuardProjectConfig inside
// the transaction that holds the organization's integration lock, so two
// saves cannot both fit under the cap. The claims are provisioned in that
// same call, before the row is stored: a provisioning failure stores nothing
// (no row without a claim), and a claim created for a transaction that then
// fails is harmless, because it is not counted and the retry reattaches it
// (ProvisionExtra is idempotent for the same size, class and access mode).
package volumes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/andrewmyhre/huddle/integrations"
	kv "github.com/andrewmyhre/huddle/volumes"
)

// Kind is this integration's kind.
const Kind = integrations.KindVolumes

// DefaultClass is what a volume's class says to take the cluster's default
// class. It is resolved to the class's concrete name on save: an empty class
// would be refused by admission.
const DefaultClass = "default"

// ConfigReader reads a project's stored public config of this kind, for
// SessionMounts, which the framework calls with no config.
type ConfigReader interface {
	// ProjectConfig returns nil when the project has saved none.
	ProjectConfig(ctx context.Context, organizationID, projectID string) (map[string]any, error)
	// ProjectExists reports whether the project's row still exists, so a
	// launch that raced a project delete does not leave a claim behind.
	ProjectExists(ctx context.Context, projectID string) (bool, error)
}

// Provisioner is the cluster side: claims and the detected storage classes.
type Provisioner = kv.ExtraProvisioner

// Integration is the volumes kind. Build it with New.
type Integration struct {
	prov   kv.ExtraProvisioner
	global func() (integrations.Config, bool)
	reader ConfigReader
	warn   func(string)
	// admission says which classes the platform's claim policy admits; nil
	// means every class is taken as admitted (tests, no cluster).
	admission Admission
	// builtinState is the deployment's own built-in settings (builtin.go).
	builtinState builtinState
}

// Admission reports the storage classes the platform's admission policy
// admits for a project volume claim (IMM-3146).
type Admission interface {
	// AdmittedClasses returns the admitted class names. known is false when
	// the platform does not publish the list (an older platform): the
	// answer is then LegacyAdmitted and the reason says so.
	AdmittedClasses(ctx context.Context) (classes []string, known bool, err error)
}

// LegacyAdmitted is the one class a platform that does not publish its list
// is taken to admit: the value the policy hardcoded before IMM-3146.
const LegacyAdmitted = "longhorn"

// SetAdmission sets where the platform's admitted classes are read from.
func (i *Integration) SetAdmission(a Admission) { i.admission = a }

// admittedSet is the admitted classes, and the reason a class outside it gives.
func (i *Integration) admittedSet(ctx context.Context) (func(class string) (bool, string), error) {
	if i.admission == nil {
		return func(string) (bool, string) { return true, "" }, nil
	}
	list, known, err := i.admission.AdmittedClasses(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the platform's admitted storage classes: %w", err)
	}
	set := map[string]bool{}
	for _, c := range list {
		set[c] = true
	}
	return func(class string) (bool, string) {
		if set[class] {
			return true, ""
		}
		if !known {
			return false, fmt.Sprintf("the platform does not publish its admitted storage classes (it is older than this release), so only %s is taken as admitted; upgrade the platform chart or see docs/install.md", LegacyAdmitted)
		}
		return false, fmt.Sprintf("the platform admission policy does not admit storage class %q: add it to admittedStorageClasses in the huddle-platform chart and sync the platform (docs/install.md)", class)
	}, nil
}

// OnWarning sets where the kind reports a problem that does not stop a launch.
func (i *Integration) OnWarning(f func(string)) { i.warn = f }

var (
	_ integrations.Integration             = (*Integration)(nil)
	_ integrations.ProjectConfigGuard      = (*Integration)(nil)
	_ integrations.OrganizationRemoveGuard = (*Integration)(nil)
	_ integrations.SessionMounter          = (*Integration)(nil)
	_ integrations.ClassLister             = (*Integration)(nil)
)

// New builds the kind. global returns the kind's valid global config (the
// loaded GlobalConfig's Config(Kind)); it is a function because the global
// config is loaded after the kind is registered.
func New(prov kv.ExtraProvisioner, global func() (integrations.Config, bool), reader ConfigReader) *Integration {
	return &Integration{prov: prov, global: global, reader: reader}
}

func (*Integration) Kind() string { return Kind }

func (*Integration) Display() integrations.Display {
	return integrations.Display{Name: "Volumes", Description: "Named storage volumes for a project's sessions, mounted at /mnt/<name>."}
}

func (*Integration) Levels() []integrations.Level {
	return []integrations.Level{integrations.LevelGlobal, integrations.LevelProject}
}

func (*Integration) Requires() []integrations.Kind { return nil }

func (*Integration) AuthModel() integrations.AuthModel { return integrations.AuthKeys }

const globalSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "enabled": {"type": "boolean", "description": "Turns project volumes on."},
    "classes": {
      "type": "array",
      "description": "The storage classes a volume may use.",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "name": {"type": "string", "minLength": 1, "x-options": "storage-classes", "description": "A StorageClass of the cluster."},
          "access_mode": {"type": "string", "enum": ["ReadWriteMany", "ReadWriteOnce"], "default": "ReadWriteMany"},
          "largest": {"type": "string", "minLength": 1, "examples": ["50Gi"], "description": "The largest volume of this class, a whole number of bytes such as 50Gi."},
          "smallest": {"type": "string", "minLength": 1, "examples": ["1Gi"], "description": "The smallest volume of this class, a whole number of bytes. Defaults to 1Gi."}
        },
        "required": ["name", "largest"]
      }
    },
    "org_cap": {"type": "string", "minLength": 1, "examples": ["200Gi"], "description": "The total size of all an organization's volumes, kept ones included, a Kubernetes quantity."},
    "max_volumes": {"type": "integer", "minimum": 1, "description": "The most volumes one project may hold, kept ones included. Defaults to 10."},
    "builtin": {
      "type": "object",
      "additionalProperties": false,
      "description": "The built-in volumes every project and session gets. A change applies to claims made after the save; a claim that exists is reused as it is.",
      "properties": {
        "sessions": {
          "type": "object",
          "additionalProperties": false,
          "description": "A project's sessions volume (the agent's own state), mounted at /sessions.",
          "properties": {
            "class": {"type": "string", "minLength": 1, "x-options": "storage-classes", "description": "A storage class the platform admits."},
            "access_mode": {"type": "string", "enum": ["ReadWriteMany", "ReadWriteOnce"], "default": "ReadWriteMany", "description": "ReadWriteMany lets a project's sessions run on different nodes."},
            "size": {"type": "string", "minLength": 1, "examples": ["1Gi", "5Gi"], "description": "A whole number of bytes such as 1Gi, at most max_size."}
          }
        },
        "repos": {
          "type": "object",
          "additionalProperties": false,
          "description": "A session's repository workspace, mounted at /repos. It is ReadWriteOnce.",
          "properties": {
            "class": {"type": "string", "minLength": 1, "x-options": "storage-classes", "description": "A storage class the platform admits."},
            "size": {"type": "string", "minLength": 1, "examples": ["10Gi", "20Gi"], "description": "A whole number of bytes such as 10Gi, at most max_size."}
          }
        },
        "max_size": {"type": "string", "minLength": 1, "examples": ["1Ti"], "description": "The largest size a built-in volume may be. Defaults to 1Ti."}
      }
    }
  }
}`

const projectSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "volumes": {
      "type": "array",
      "description": "The project's volumes. Taking one out keeps its data and still counts it toward the organization's cap.",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "name": {"type": "string", "minLength": 1, "maxLength": 14, "description": "A lowercase DNS label of at most 14 characters; mounted at /mnt/<name>."},
          "size": {"type": "string", "minLength": 1, "examples": ["10Gi"], "description": "A whole number of bytes such as 10Gi, within the class's smallest and largest. It cannot be changed later."},
          "class": {"type": "string", "x-options": "storage-classes", "description": "An allowed storage class, or default for the cluster's default class."}
        },
        "required": ["name", "size"]
      }
    },
    "retained": {
      "type": "array",
      "readOnly": true,
      "description": "Volumes taken out whose data is kept until the project is deleted. Set by the server."
    }
  },
  "required": ["volumes"]
}`

func (*Integration) Schema(level integrations.Level) json.RawMessage {
	switch level {
	case integrations.LevelGlobal:
		return json.RawMessage(globalSchema)
	case integrations.LevelProject:
		return json.RawMessage(projectSchema)
	}
	return nil
}

// vol is one volume as stored.
type vol struct {
	Name  string `json:"name"`
	Size  string `json:"size"`
	Class string `json:"class,omitempty"`
}

type classCfg struct {
	Name       string `json:"name"`
	AccessMode string `json:"access_mode,omitempty"`
	Largest    string `json:"largest"`
	Smallest   string `json:"smallest,omitempty"`
}

type globalCfg struct {
	Enabled bool       `json:"enabled"`
	Classes []classCfg `json:"classes"`
	OrgCap  string     `json:"org_cap"`
	// MaxVolumes is the most volumes one project holds, kept ones included.
	MaxVolumes int `json:"max_volumes,omitempty"`
}

// builtinCfg is the stored built-in volume settings (IMM-3151). Every field is
// optional: a missing one is the seed from the environment, then the code
// default.
type builtinCfg struct {
	Sessions struct {
		Class      string `json:"class,omitempty"`
		AccessMode string `json:"access_mode,omitempty"`
		Size       string `json:"size,omitempty"`
	} `json:"sessions"`
	Repos struct {
		Class string `json:"class,omitempty"`
		Size  string `json:"size,omitempty"`
	} `json:"repos"`
	MaxSize string `json:"max_size,omitempty"`
}

// DefaultBuiltinMaxSize is the largest built-in volume when the global config
// sets no max_size: the repository workspace admission policy's own ceiling.
const DefaultBuiltinMaxSize = "1Ti"

// Defaults for the settings the global config may leave out.
const (
	DefaultSmallest   = "1Gi"
	DefaultMaxVolumes = 10
	// provisionTimeout bounds the cluster calls a save makes while it holds
	// the organization lock and a database connection.
	provisionTimeout = 20 * time.Second
)

// limits is a parsed global config.
type limits struct {
	enabled  bool
	classes  map[string]classCfg
	largest  map[string]resource.Quantity
	smallest map[string]resource.Quantity
	cap      resource.Quantity
	maxVols  int
}

func parseQuantity(what, s string) (resource.Quantity, error) {
	q, err := resource.ParseQuantity(strings.TrimSpace(s))
	if err != nil {
		return q, fmt.Errorf("%s %q is not a size such as 10Gi", what, s)
	}
	if q.Sign() <= 0 {
		return q, fmt.Errorf("%s %q must be more than zero", what, s)
	}
	return q, nil
}

// parseBytes is parseQuantity for a size that becomes a claim: a whole number
// of bytes. A fractional size (1n, 1u) is a real claim that the cap would
// barely count, so a thousand of them would slip under it.
func parseBytes(what, s string) (resource.Quantity, error) {
	q, err := parseQuantity(what, s)
	if err != nil {
		return q, err
	}
	if _, ok := q.AsInt64(); !ok {
		return q, fmt.Errorf("%s %q must be a whole number of bytes", what, s)
	}
	return q, nil
}

func decode(public map[string]any, into any) error {
	raw, err := json.Marshal(public)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

func parseGlobal(public map[string]any) (limits, error) {
	var g globalCfg
	if err := decode(public, &g); err != nil {
		return limits{}, err
	}
	l := limits{enabled: g.Enabled, classes: map[string]classCfg{}, largest: map[string]resource.Quantity{}, smallest: map[string]resource.Quantity{}, maxVols: g.MaxVolumes}
	if l.maxVols == 0 {
		l.maxVols = DefaultMaxVolumes
	}
	var err error
	// The global config also carries the built-in settings (IMM-3151), so a
	// config that only sets those is valid and leaves extra volumes off.
	if g.Enabled || strings.TrimSpace(g.OrgCap) != "" {
		if l.cap, err = parseQuantity("org_cap", g.OrgCap); err != nil {
			return limits{}, err
		}
	}
	for _, c := range g.Classes {
		if _, dup := l.classes[c.Name]; dup {
			return limits{}, fmt.Errorf("class %q is listed twice", c.Name)
		}
		if c.Name == DefaultClass {
			return limits{}, fmt.Errorf("a class cannot be named %q: that word means the cluster's default", DefaultClass)
		}
		q, err := parseBytes("class "+c.Name+" largest", c.Largest)
		if err != nil {
			return limits{}, err
		}
		small := c.Smallest
		if small == "" {
			small = DefaultSmallest
		}
		sq, err := parseBytes("class "+c.Name+" smallest", small)
		if err != nil {
			return limits{}, err
		}
		if sq.Cmp(q) > 0 {
			return limits{}, fmt.Errorf("class %q smallest %s is above its largest %s", c.Name, small, c.Largest)
		}
		l.classes[c.Name], l.largest[c.Name], l.smallest[c.Name] = c, q, sq
	}
	return l, nil
}

func (i *Integration) limits() (limits, bool, error) {
	if i.global == nil {
		return limits{}, false, nil
	}
	cfg, ok := i.global()
	if !ok {
		return limits{}, false, nil
	}
	l, err := parseGlobal(cfg.Public)
	if err != nil {
		return limits{}, false, err
	}
	return l, l.enabled, nil
}

// Validate checks a level's own rules: for global, the sizes and class names;
// for a project, the names, sizes and that no name is listed twice.
func (i *Integration) Validate(ctx context.Context, level integrations.Level, cfg integrations.Config) error {
	switch level {
	case integrations.LevelGlobal:
		if _, err := parseGlobal(cfg.Public); err != nil {
			return err
		}
		return i.validateBuiltin(ctx, cfg.Public)
	case integrations.LevelProject:
		vols, err := volsOf(cfg.Public, "volumes")
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, v := range vols {
			if !kv.ValidVolumeName(v.Name) {
				return fmt.Errorf("volume name %q must be a lowercase DNS label of 1 to %d characters", v.Name, kv.MaxVolumeNameLen)
			}
			if seen[v.Name] {
				return fmt.Errorf("volume %q is listed twice", v.Name)
			}
			seen[v.Name] = true
			if _, err := parseBytes("volume "+v.Name+" size", v.Size); err != nil {
				return err
			}
		}
	}
	return nil
}

func volsOf(public map[string]any, key string) ([]vol, error) {
	raw, ok := public[key]
	if !ok || raw == nil {
		return nil, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var out []vol
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s is not a list of volumes", key)
	}
	return out, nil
}

// Test reports whether the cluster offers any of the allowed classes.
func (i *Integration) Test(ctx context.Context, _ integrations.Host, _ integrations.Config) (integrations.TestResult, error) {
	l, on, err := i.limits()
	if err != nil {
		return integrations.TestResult{Message: err.Error()}, nil
	}
	if !on {
		return integrations.TestResult{Message: "project volumes are not turned on for this installation"}, nil
	}
	got, err := i.offeredAdmitted(ctx, l)
	if err != nil {
		return integrations.TestResult{}, err
	}
	if len(got) == 0 {
		return integrations.TestResult{Message: "the cluster offers none of the allowed storage classes"}, nil
	}
	return integrations.TestResult{OK: true, Message: fmt.Sprintf("%d storage classes offered", len(got))}, nil
}

// offered is the cluster's StorageClasses that the global config also names
// (IMM-3282). The env allow-list no longer limits it. Where the API's role may
// only get classes, the cluster side falls back to the allow-listed ones.
func (i *Integration) offered(ctx context.Context, l limits) ([]kv.StorageClass, error) {
	var all []kv.StorageClass
	var err error
	if cl, ok := i.prov.(clusterLister); ok {
		all, err = cl.ClusterStorageClasses(ctx)
	} else {
		all, err = i.prov.StorageClasses(ctx)
	}
	if err != nil {
		return nil, err
	}
	var out []kv.StorageClass
	for _, c := range all {
		if _, ok := l.classes[c.Name]; ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// admittedOrLegacy is admittedSet, except that a platform list that cannot be
// read admits only longhorn, with a warning saying why.
func (i *Integration) admittedOrLegacy(ctx context.Context) func(class string) (bool, string) {
	admitted, err := i.admittedSet(ctx)
	if err != nil {
		if i.warn != nil {
			i.warn(fmt.Sprintf("volumes: %v: taking only %s as admitted", err, LegacyAdmitted))
		}
		return func(c string) (bool, string) {
			if c == LegacyAdmitted {
				return true, ""
			}
			return false, fmt.Sprintf("the platform's admitted storage classes could not be read, so only %s is taken as admitted", LegacyAdmitted)
		}
	}
	return admitted
}

// offeredAdmitted is offered narrowed to the classes the platform admits: what
// a project may pick. When the platform's list cannot be read, only longhorn is
// taken as admitted and the reason is logged.
func (i *Integration) offeredAdmitted(ctx context.Context, l limits) ([]kv.StorageClass, error) {
	got, err := i.offered(ctx, l)
	if err != nil {
		return nil, err
	}
	admitted := i.admittedOrLegacy(ctx)
	var out []kv.StorageClass
	for _, c := range got {
		if ok, _ := admitted(c.Name); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

func sum(total *resource.Quantity, vols ...[]vol) error {
	for _, list := range vols {
		for _, v := range list {
			q, err := resource.ParseQuantity(strings.TrimSpace(v.Size))
			if err != nil {
				return fmt.Errorf("a stored volume %q has size %q", v.Name, v.Size)
			}
			total.Add(q)
		}
	}
	return nil
}

func byName(list []vol) map[string]vol {
	m := make(map[string]vol, len(list))
	for _, v := range list {
		m[v.Name] = v
	}
	return m
}

func sameSize(a, b string) bool {
	qa, ea := resource.ParseQuantity(strings.TrimSpace(a))
	qb, eb := resource.ParseQuantity(strings.TrimSpace(b))
	return ea == nil && eb == nil && qa.Cmp(qb) == 0
}

func toAny(list []vol) []any {
	out := make([]any, 0, len(list))
	for _, v := range list {
		out = append(out, map[string]any{"name": v.Name, "size": v.Size, "class": v.Class})
	}
	return out
}

// OfferedClasses is the classes a project may pick, with the config's size
// limits, sorted by name: see offeredAdmitted. Empty while the kind is off.
func (i *Integration) OfferedClasses(ctx context.Context) ([]integrations.ClassOffer, error) {
	l, on, err := i.limits()
	if err != nil || !on {
		return nil, err
	}
	got, err := i.offeredAdmitted(ctx, l)
	if err != nil {
		return nil, fmt.Errorf("list storage classes: %w", err)
	}
	out := make([]integrations.ClassOffer, 0, len(got))
	for _, c := range got {
		small, large := l.smallest[c.Name], l.largest[c.Name]
		out = append(out, integrations.ClassOffer{Name: c.Name, Provisioner: c.Provisioner, Default: c.Default,
			Smallest: small.String(), Largest: large.String()})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

// GuardProjectConfig applies the save rules and provisions the claims of
// volumes that are new or reattached. It returns the config to store: the
// volumes with concrete classes, and the retained list.
func (i *Integration) GuardProjectConfig(ctx context.Context, in integrations.ProjectConfigSave) (map[string]any, error) {
	// The save holds the organization lock and a database connection: a hung
	// cluster API must not hold them for ever.
	ctx, cancel := context.WithTimeout(ctx, provisionTimeout)
	defer cancel()
	l, on, err := i.limits()
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, integrations.Refusal("project volumes are not turned on for this installation")
	}
	offered, err := i.offered(ctx, l)
	if err != nil {
		return nil, fmt.Errorf("list storage classes: %w", err)
	}
	admitted := i.admittedOrLegacy(ctx)
	offeredSet := map[string]bool{}
	defaultClass := ""
	for _, c := range offered {
		offeredSet[c.Name] = true
		if ok, _ := admitted(c.Name); ok && c.Default {
			defaultClass = c.Name
		}
	}
	want, err := volsOf(in.New, "volumes")
	if err != nil {
		return nil, err
	}
	oldActive, err := volsOf(in.Old, "volumes")
	if err != nil {
		return nil, err
	}
	oldRetained, err := volsOf(in.Old, "retained")
	if err != nil {
		return nil, err
	}
	active, retained := byName(oldActive), byName(oldRetained)

	var final, provision []vol
	for _, v := range want {
		asked := strings.TrimSpace(v.Class)
		useDefault := asked == "" || asked == DefaultClass
		switch {
		case hasKey(active, v.Name):
			// Already mounted: nothing may change. No resize (owner decision).
			// "default" means the class it was made with, not whatever the
			// cluster default is today.
			o := active[v.Name]
			if useDefault {
				asked = o.Class
			}
			if !sameSize(o.Size, v.Size) || o.Class != asked {
				return nil, integrations.Refusal(fmt.Sprintf("volume %q is %s of class %s and cannot be resized or moved to another class", v.Name, o.Size, o.Class))
			}
			v = o
		case hasKey(retained, v.Name):
			// Re-adding a removed name reattaches its claim and data.
			o := retained[v.Name]
			if useDefault {
				asked = o.Class
			}
			if !sameSize(o.Size, v.Size) || o.Class != asked {
				return nil, integrations.Refusal(fmt.Sprintf("volume %q was removed and its data is kept as %s of class %s: add it back with the same size and class", v.Name, o.Size, o.Class))
			}
			v = o
			delete(retained, v.Name)
			provision = append(provision, v)
		default:
			if useDefault {
				if defaultClass == "" {
					return nil, integrations.Refusal(fmt.Sprintf("volume %q asks for the default class, but the cluster's default storage class is not one of the allowed ones", v.Name))
				}
				asked = defaultClass
			}
			v.Class = asked
			if !offeredSet[v.Class] {
				return nil, integrations.Refusal(fmt.Sprintf("volume %q: storage class %q is not offered", v.Name, v.Class))
			}
			if ok, why := admitted(v.Class); !ok {
				return nil, integrations.Refusal(fmt.Sprintf("volume %q: storage class %q cannot be used: %s", v.Name, v.Class, why))
			}
			q, err := parseBytes("volume "+v.Name+" size", v.Size)
			if err != nil {
				return nil, integrations.Refusal(err.Error())
			}
			if largest := l.largest[v.Class]; q.Cmp(largest) > 0 {
				return nil, integrations.Refusal(fmt.Sprintf("volume %q is %s, over the largest %s allowed for class %s", v.Name, v.Size, largest.String(), v.Class))
			}
			if smallest := l.smallest[v.Class]; q.Cmp(smallest) < 0 {
				return nil, integrations.Refusal(fmt.Sprintf("volume %q is %s, under the smallest %s allowed for class %s", v.Name, v.Size, smallest.String(), v.Class))
			}
			provision = append(provision, v)
		}
		final = append(final, v)
	}
	// Taken out: kept, so still counted and still reattachable.
	kept := map[string]bool{}
	for _, v := range final {
		kept[v.Name] = true
	}
	for _, o := range oldActive {
		if !kept[o.Name] {
			retained[o.Name] = o
		}
	}
	var retainedList []vol
	for _, v := range retained {
		retainedList = append(retainedList, v)
	}
	sort.Slice(retainedList, func(a, b int) bool { return retainedList[a].Name < retainedList[b].Name })

	// Kept volumes count toward the project's limit, so adding and removing
	// names cannot make an unbounded number of claims.
	if n := len(final) + len(retainedList); n > l.maxVols {
		return nil, integrations.Refusal(fmt.Sprintf("a project may hold %d volumes, kept ones included; this would be %d", l.maxVols, n))
	}

	// The organization's total: this project's volumes and kept ones, and
	// every other project's, whatever the class.
	var total resource.Quantity
	if err := sum(&total, final, retainedList); err != nil {
		return nil, err
	}
	for _, o := range in.Others {
		a, err := volsOf(o.Public, "volumes")
		if err != nil {
			return nil, err
		}
		r, err := volsOf(o.Public, "retained")
		if err != nil {
			return nil, err
		}
		if err := sum(&total, a, r); err != nil {
			return nil, err
		}
	}
	if total.Cmp(l.cap) > 0 {
		return nil, integrations.Refusal(fmt.Sprintf("the organization's volumes would total %s, over its cap of %s (volumes taken out but kept count)", total.String(), l.cap.String()))
	}

	if len(provision) > 0 {
		extra := make([]kv.ExtraVolume, 0, len(provision))
		for _, v := range provision {
			extra = append(extra, kv.ExtraVolume{Name: v.Name, Size: v.Size, Class: v.Class, AccessMode: l.classes[v.Class].AccessMode})
		}
		if err := i.prov.ProvisionExtra(ctx, in.ProjectID, extra); err != nil {
			if errors.Is(err, kv.ErrClaimMismatch) {
				// Fixed text: the error names claims and cluster internals.
				return nil, integrations.Refusal("a volume's claim already exists with a different size, class or access mode; its volume cannot be resized or moved")
			}
			return nil, fmt.Errorf("provision volumes: %w", err)
		}
	}
	out := map[string]any{}
	for k, v := range in.New {
		out[k] = v
	}
	out["volumes"] = toAny(final)
	out["retained"] = toAny(retainedList)
	return out, nil
}

func hasKey(m map[string]vol, k string) bool { _, ok := m[k]; return ok }

// GuardProjectConfigRemove refuses to drop a project's config while it holds
// volumes or kept ones: the claims stay until the project is deleted, and
// dropping the record would leave them uncounted and unreachable.
func (i *Integration) GuardProjectConfigRemove(_ context.Context, in integrations.ProjectConfigSave) error {
	a, _ := volsOf(in.Old, "volumes")
	r, _ := volsOf(in.Old, "retained")
	if len(a)+len(r) > 0 {
		return integrations.Refusal("this project has volumes, or removed ones whose data is kept until the project is deleted, so its volumes config cannot be removed")
	}
	return nil
}

// SessionMounts is one mount per volume mounted now, after making sure each
// one's claim exists. A volume taken out is not mounted, whatever its claim
// still holds.
func (i *Integration) SessionMounts(ctx context.Context, _ integrations.Host, c integrations.Call) ([]integrations.Mount, error) {
	if _, on, err := i.limits(); err != nil || !on {
		return nil, err
	}
	public, err := i.reader.ProjectConfig(ctx, c.OrganizationID, c.ProjectID)
	if err != nil {
		return nil, err
	}
	vols, err := volsOf(public, "volumes")
	if err != nil {
		return nil, err
	}
	// Self-heal (IMM-3030): a save whose database commit failed after its
	// claims were created, or a claim deleted by hand, would leave a mount
	// pointing at a claim that is not there, and the pod would wait on it
	// forever. Only a MISSING claim is created: one that exists is mounted
	// whatever its settings, so an operator's edit of the class list cannot
	// stop every launch (a differing claim is warned about). The calls are
	// bounded, as a save's are, because a launch must not hang on the cluster.
	if len(vols) > 0 {
		cctx, cancel := context.WithTimeout(ctx, provisionTimeout)
		defer cancel()
		l, _, err := i.limits()
		if err != nil {
			return nil, err
		}
		extra := make([]kv.ExtraVolume, 0, len(vols))
		for _, v := range vols {
			extra = append(extra, kv.ExtraVolume{Name: v.Name, Size: v.Size, Class: v.Class, AccessMode: l.classes[v.Class].AccessMode})
		}
		created, differing, err := i.prov.EnsureExtra(cctx, c.ProjectID, extra)
		if i.warn != nil && len(differing) > 0 {
			i.warn(fmt.Sprintf("volumes: project %s: claims %v differ from the volumes config and are mounted as they are", c.ProjectID, differing))
		}
		if err != nil {
			return nil, fmt.Errorf("ensure the project's volume claims: %w", err)
		}
		if len(created) > 0 {
			// The project may have been deleted since the config was read, and
			// its delete may already have removed its claims: remove what was
			// just made and refuse the launch.
			exists, err := i.reader.ProjectExists(cctx, c.ProjectID)
			if err != nil {
				return nil, fmt.Errorf("check the project still exists: %w", err)
			}
			if !exists {
				if rerr := i.prov.RemoveExtras(cctx, c.ProjectID); rerr != nil && i.warn != nil {
					i.warn(fmt.Sprintf("volumes: project %s was deleted during a launch and its new claims %v could not be removed: %v", c.ProjectID, created, rerr))
				}
				return nil, errors.New("the project was deleted")
			}
		}
	}
	var out []integrations.Mount
	for _, v := range vols {
		out = append(out, integrations.Mount{Name: v.Name, ClaimName: kv.ExtraClaim(c.ProjectID, v.Name), Path: "/mnt/" + v.Name})
	}
	return out, nil
}

// GuardOrganizationRemove refuses to remove the integration while any project
// holds volumes or kept ones: removal cascades the project configs, which
// would reset the organization's cap and orphan the kept claims. Turning the
// integration off is allowed: the row and the configs stay.
func (i *Integration) GuardOrganizationRemove(_ context.Context, in integrations.OrganizationRemove) error {
	for _, p := range in.Projects {
		a, _ := volsOf(p.Public, "volumes")
		r, _ := volsOf(p.Public, "retained")
		if len(a)+len(r) > 0 {
			return integrations.Refusal("projects in this organization hold volumes, or removed ones whose data is kept until their project is deleted, so volumes cannot be removed: turn it off instead")
		}
	}
	return nil
}

// ClusterClass is one StorageClass of the cluster for the admin's picker
// (IMM-3146), with whether the platform admits it for project volumes.
type ClusterClass struct {
	Name          string
	Provisioner   string
	ReclaimPolicy string
	BindingMode   string
	Default       bool
	Admitted      bool
	// Reason says why a class is not admitted; empty when it is.
	Reason string
}

// clusterLister is the optional cluster side that lists every StorageClass.
type clusterLister interface {
	ClusterStorageClasses(ctx context.Context) ([]kv.StorageClass, error)
}

// ClusterClasses lists the cluster's StorageClasses, sorted by name, each
// marked admitted or not by the platform's policy. Where the provisioner
// cannot list every class it falls back to the allow-listed ones.
func (i *Integration) ClusterClasses(ctx context.Context) ([]ClusterClass, error) {
	var all []kv.StorageClass
	var err error
	if l, ok := i.prov.(clusterLister); ok {
		all, err = l.ClusterStorageClasses(ctx)
	} else {
		all, err = i.prov.StorageClasses(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("list storage classes: %w", err)
	}
	admitted, err := i.admittedSet(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ClusterClass, 0, len(all))
	for _, c := range all {
		ok, why := admitted(c.Name)
		out = append(out, ClusterClass{Name: c.Name, Provisioner: c.Provisioner, ReclaimPolicy: c.ReclaimPolicy,
			BindingMode: c.BindingMode, Default: c.Default, Admitted: ok, Reason: why})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}
