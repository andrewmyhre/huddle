package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/skills"
)

// IMM-2878: skills in a session's launch config and the bundle fetch on the
// hub stream. The SQL of the resolver is tested against Postgres in
// db/skills_resolve_test.go.

const (
	skA = "aaaaaaaa-aaaa-4aaa-8aaa-000000000001"
	skB = "aaaaaaaa-aaaa-4aaa-8aaa-000000000002"
	skC = "aaaaaaaa-aaaa-4aaa-8aaa-000000000003"
)

// fakeSkills is the SkillSource: a launch set, bundles by id, the ids fetched.
type fakeSkills struct {
	mu      sync.Mutex
	set     []skills.Launched
	listErr error
	bundles map[string]skills.Fetched
	fetchFn func(id string) error
	asked   int
	fetched []string
}

func (f *fakeSkills) Launch(context.Context, pgtype.UUID) ([]skills.Launched, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	return append([]skills.Launched(nil), f.set...), f.listErr
}

func (f *fakeSkills) Fetch(_ context.Context, id pgtype.UUID) (skills.Fetched, error) {
	s := uuidString(id)
	f.mu.Lock()
	f.fetched = append(f.fetched, s)
	fn := f.fetchFn
	f.mu.Unlock()
	if fn != nil {
		if err := fn(s); err != nil {
			return skills.Fetched{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.bundles[s]
	if !ok {
		return skills.Fetched{}, skills.ErrNotFound
	}
	return b, nil
}

func (f *fakeSkills) fetchedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.fetched...)
}

func (f *fakeSkills) askCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

func newFakeSkills() *fakeSkills {
	return &fakeSkills{
		set: []skills.Launched{{ID: skA, Name: "pdf", SHA256: strings.Repeat("ab", 32)}, {ID: skB, Name: "xlsx", SHA256: strings.Repeat("cd", 32)}},
		bundles: map[string]skills.Fetched{
			skA: {Bundle: []byte("zip-a"), SHA256: []byte("sha-a")},
			skB: {Bundle: []byte("zip-b"), SHA256: []byte("sha-b")},
			skC: {Bundle: []byte("zip-c-not-in-any-set"), SHA256: []byte("sha-c")},
		},
	}
}

func skillEnvOf(t *testing.T, env map[string]string) []skills.Launched {
	t.Helper()
	v, ok := env[SkillsEnv]
	if !ok {
		return nil
	}
	var out []skills.Launched
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		t.Fatalf("%s = %q: %v", SkillsEnv, v, err)
	}
	return out
}

// skillRun starts a run whose plan carries set, as mcpRig.run does.
func (rig *mcpRig) skillRun(t *testing.T, unattended bool, src *fakeSkills, set []skills.Launched) (*sessionRun, *fakeLabSession) {
	t.Helper()
	rig.runner.skills = src
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
		skills:  set,
	}
	r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1, Unattended: unattended}, p, "go", nil)
	if err != nil {
		t.Fatal(err)
	}
	rig.hello(t, r)
	return r, rig.sessionOf(t, r)
}

func (s *fakeLabSession) RespondSkillBundle(_ context.Context, r *harnessv1.SkillBundle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.skillBundles = append(s.skillBundles, r)
	return nil
}

func (s *fakeLabSession) waitSkill(t *testing.T, id string) *harnessv1.SkillBundle {
	t.Helper()
	var out *harnessv1.SkillBundle
	waitUntil(t, "the skill answer "+id, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, r := range s.skillBundles {
			if r.GetRequestId() == id {
				out = r
			}
		}
		return out != nil
	})
	return out
}

func skillFetchMsg(rid, sid string) *harnessv1.FromHarness {
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_SkillFetch{SkillFetch: &harnessv1.SkillFetch{RequestId: rid, SkillId: sid}}}
}

// The launch config lists id, name and digest and no bytes, and is absent for
// none.
// Kills: env written for an unattended run (assertion); env written when the
// set is empty (assertion); the bytes in the env (assertion).
func TestSkillsLaunchEnv(t *testing.T) {
	src := newFakeSkills()
	rig := newMCPRig(t)
	_, s := rig.skillRun(t, false, src, src.set)
	got := skillEnvOf(t, s.spec.Env)
	if len(got) != 2 || got[0] != src.set[0] || got[1] != src.set[1] {
		t.Fatalf("%s = %+v, want %+v", SkillsEnv, got, src.set)
	}
	if strings.Contains(s.spec.Env[SkillsEnv], "zip-") {
		t.Errorf("the env carries bundle bytes: %s", s.spec.Env[SkillsEnv])
	}
	if _, err := hex.DecodeString(got[0].SHA256); err != nil {
		t.Errorf("sha256 %q is not hex", got[0].SHA256)
	}
	// None: no variable.
	rig2 := newMCPRig(t)
	_, s2 := rig2.skillRun(t, false, src, nil)
	if v, ok := s2.spec.Env[SkillsEnv]; ok {
		t.Errorf("%s = %q with no skills", SkillsEnv, v)
	}
	// Unattended: none even when the plan lists some.
	rig3 := newMCPRig(t)
	rig3.launcher.caps = unattendedCaps()
	r3, s3 := rig3.skillRun(t, true, src, src.set)
	if v, ok := s3.spec.Env[SkillsEnv]; ok {
		t.Errorf("an unattended session was given %s = %q", SkillsEnv, v)
	}
	s3.send(skillFetchMsg("u1", skA))
	if res := s3.waitSkill(t, "u1"); res.GetErrorKind() != harnessv1.SkillErrorKind_SKILL_ERROR_KIND_NOT_IN_SET || len(res.GetBundle()) != 0 {
		t.Errorf("an unattended session's fetch = %+v", res)
	}
	_ = r3
}

// The fetch answers only for an id in the run's launch set.
// Kills: the set guard removed (assertion: the bundle of skC, which no set has,
// is served and the source is asked); the digest dropped (assertion).
func TestSkillFetchRefusesWhatIsNotInTheSet(t *testing.T) {
	src := newFakeSkills()
	rig := newMCPRig(t)
	_, s := rig.skillRun(t, false, src, src.set)
	s.send(skillFetchMsg("f1", skA))
	ok := s.waitSkill(t, "f1")
	if ok.GetError() != "" || string(ok.GetBundle()) != "zip-a" || string(ok.GetSha256()) != "sha-a" || ok.GetSkillId() != skA {
		t.Fatalf("fetch of a launched skill = %+v", ok)
	}
	for rid, sid := range map[string]string{"f2": skC, "f3": "not-a-uuid", "f4": "", "f5": strings.ToUpper(skA)} {
		s.send(skillFetchMsg(rid, sid))
		res := s.waitSkill(t, rid)
		if res.GetErrorKind() != harnessv1.SkillErrorKind_SKILL_ERROR_KIND_NOT_IN_SET || res.GetError() != skillNotInSetText || len(res.GetBundle()) != 0 {
			t.Errorf("fetch of %q = %+v, want NOT_IN_SET and no bytes", sid, res)
		}
	}
	if got := src.fetchedIDs(); len(got) != 1 || got[0] != skA {
		t.Errorf("the source was read for %v, want only the launched skill", got)
	}
}

// A skill deleted since the launch is GONE; a failed read is a fixed INTERNAL
// that does not carry the error; a request without an id is ignored.
// Kills: ErrNotFound mapped to INTERNAL (assertion); the raw error in the text
// (assertion).
func TestSkillFetchGoneAndFailed(t *testing.T) {
	src := newFakeSkills()
	delete(src.bundles, skB)
	src.fetchFn = func(id string) error {
		if id == skA {
			return errors.New("connection refused to db.internal:5432")
		}
		return nil
	}
	rig := newMCPRig(t)
	_, s := rig.skillRun(t, false, src, src.set)
	s.send(skillFetchMsg("g1", skB))
	if res := s.waitSkill(t, "g1"); res.GetErrorKind() != harnessv1.SkillErrorKind_SKILL_ERROR_KIND_GONE || res.GetError() != skillGoneText {
		t.Errorf("deleted skill = %+v", res)
	}
	s.send(skillFetchMsg("g2", skA))
	if res := s.waitSkill(t, "g2"); res.GetErrorKind() != harnessv1.SkillErrorKind_SKILL_ERROR_KIND_INTERNAL || res.GetError() != skillInternalText || strings.Contains(res.GetError(), "5432") {
		t.Errorf("failed read = %+v", res)
	}
	s.send(skillFetchMsg("", skA))
	s.send(skillFetchMsg("g3", skA))
	s.waitSkill(t, "g3")
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.skillBundles {
		if r.GetRequestId() == "" {
			t.Errorf("a request with no id was answered: %+v", r)
		}
	}
}

// A server with no skill source refuses every fetch.
func TestSkillFetchWithNoSource(t *testing.T) {
	src := newFakeSkills()
	rig := newMCPRig(t)
	_, s := rig.skillRun(t, false, src, src.set)
	rig.runner.skills = nil
	s.send(skillFetchMsg("n1", skA))
	if res := s.waitSkill(t, "n1"); res.GetErrorKind() != harnessv1.SkillErrorKind_SKILL_ERROR_KIND_INTERNAL || len(res.GetBundle()) != 0 {
		t.Errorf("fetch with no source = %+v", res)
	}
}

// A create launches with the project's resolved skills; a resolution that
// fails launches with none, and the launch goes ahead; an unattended create
// never asks.
// Kills: withSkills not called from createPlan (assertion: no env); the
// unattended guard dropped (assertion: the source is asked).
func TestSkillsAtCreateAndFailure(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	src := newFakeSkills()
	rig.api.WithSkills(src)
	rig.create(t, "hello")
	waitUntil(t, "the launch", func() bool { return len(rig.launcher.all()) == 1 })
	if got := skillEnvOf(t, rig.launcher.all()[0].spec.Env); len(got) != 2 || got[0].Name != "pdf" {
		t.Fatalf("create launched with %+v", got)
	}

	bad := newConvAPIRig(t, nil)
	bad.api.WithSkills(&fakeSkills{listErr: errors.New("db down")})
	bad.create(t, "hello")
	waitUntil(t, "the launch", func() bool { return len(bad.launcher.all()) == 1 })
	if v, ok := bad.launcher.all()[0].spec.Env[SkillsEnv]; ok {
		t.Errorf("a failed resolution launched with %q", v)
	}

	un := newPartRig(t)
	usrc := newFakeSkills()
	un.api.WithSkills(usrc)
	un.launcher.caps = unattendedCaps()
	un.createExtra(t, map[string]any{"unattended": true})
	waitUntil(t, "the launch", func() bool { return len(un.launcher.all()) == 1 })
	if v, ok := un.launcher.all()[0].spec.Env[SkillsEnv]; ok || usrc.askCount() != 0 {
		t.Errorf("an unattended create has %q and asked the source %d times", v, usrc.askCount())
	}
}

// A resume resolves afresh: a skill switched off or uploaded after the first
// launch is seen by the relaunch.
// Kills: withSkills missing from the resume path (assertion: the relaunch has
// the first launch's set, or none).
func TestSkillsAtResume(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	src := newFakeSkills()
	rig.api.WithSkills(src)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	src.mu.Lock()
	src.set = src.set[:1] // the project switched xlsx off meanwhile
	src.mu.Unlock()
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	all := rig.launcher.all()
	if len(all) != 2 {
		t.Fatalf("%d launches, want 2", len(all))
	}
	if got := skillEnvOf(t, all[1].spec.Env); len(got) != 1 || got[0].Name != "pdf" {
		t.Errorf("the relaunch has %+v, want only pdf", got)
	}
}

// A dispatched child inherits its parent's resolved set as the parent launched
// with it, not a fresh resolution.
// Kills: dispatchChild not copying the parent's set (assertion: the child has
// the source's current set); the child's skillSet not built (fetch refused).
func TestSkillsChildInheritsParents(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	src := newFakeSkills()
	rig.api.WithSkills(src)
	rig.api.runner.mu.Lock()
	parent := rig.api.runner.active[rig.parent.ID]
	rig.api.runner.mu.Unlock()
	if parent == nil {
		t.Fatal("the parent is not running")
	}
	parent.skills = src.set[:1] // the parent launched with pdf only
	// The project's set has since changed.
	src.mu.Lock()
	src.set = []skills.Launched{{ID: skC, Name: "other", SHA256: strings.Repeat("ee", 32)}}
	src.mu.Unlock()
	sendDispatch(rig.ps, "d1", "work")
	rig.ps.waitResult(t, "d1")
	child := rig.launcher.all()[1]
	if got := skillEnvOf(t, child.spec.Env); len(got) != 1 || got[0].ID != skA {
		t.Fatalf("child %s = %+v, want the parent's pdf only", SkillsEnv, got)
	}
}

// The effective-skills routes, behind the resolver's interface.
type fakeEffective struct {
	eff       []skills.Effective
	off       map[pgtype.UUID]bool
	notInh    bool
	by        string
	listErr   error
	switchErr error
}

func (f *fakeEffective) Effective(context.Context, pgtype.UUID) ([]skills.Effective, error) {
	out := append([]skills.Effective(nil), f.eff...)
	for i := range out {
		out[i].SwitchedOff = f.off[out[i].ID]
	}
	return out, f.listErr
}

func (f *fakeEffective) SwitchOff(_ context.Context, _, skill pgtype.UUID, by string) error {
	if f.notInh {
		return skills.ErrNotInherited
	}
	if f.switchErr != nil {
		return f.switchErr
	}
	f.by = by
	if f.off == nil {
		f.off = map[pgtype.UUID]bool{}
	}
	f.off[skill] = true
	return nil
}

func (f *fakeEffective) BundleFor(_ context.Context, _, skill pgtype.UUID) (string, skills.Fetched, error) {
	for _, e := range f.eff {
		if e.ID == skill && !f.off[skill] {
			return e.Name, skills.Fetched{Bundle: []byte("zip-" + e.Name)}, nil
		}
	}
	return "", skills.Fetched{}, skills.ErrNotFound
}

func (f *fakeEffective) SwitchOn(_ context.Context, _, skill pgtype.UUID, _ string) error {
	if f.notInh {
		return skills.ErrNotInherited
	}
	delete(f.off, skill)
	return nil
}

func TestEffectiveSkillRoutes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	proj := "11111111-1111-4111-8111-111111111111"
	f := &fakeEffective{eff: []skills.Effective{
		{ID: mustUUID(t, skA), Name: "pdf", Tier: skills.TierOrganization, SHA256: []byte{1, 2}},
		{ID: mustUUID(t, skB), Name: "xlsx", Tier: skills.TierProject, SHA256: []byte{3}},
	}}
	api := NewProjectEffectiveSkillAPI(f, nil)
	list, err := api.List(ctx, &ProjectEffectiveSkillsInput{ProjectID: proj})
	if err != nil || len(list.Body.Skills) != 2 || list.Body.Skills[0].Tier != "organization" || list.Body.Skills[0].SHA256 != "0102" || list.Body.Skills[0].SwitchedOff {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if _, err := api.List(ctx, &ProjectEffectiveSkillsInput{ProjectID: "nope"}); statusOf(err) != 404 {
		t.Errorf("list of a bad project = %v", err)
	}
	f.listErr = errors.New("db down")
	if _, err := api.List(ctx, &ProjectEffectiveSkillsInput{ProjectID: proj}); statusOf(err) != 500 || strings.Contains(err.Error(), "db down") {
		t.Errorf("list failure = %v", err)
	}
	f.listErr = nil

	in := &ProjectSkillOverrideInput{ProjectID: proj, SkillID: skA}
	out, err := api.setBy(ctx, in, true, "alice")
	if err != nil || !out.Body.Skill.SwitchedOff || f.by != "alice" {
		t.Fatalf("switch off = %+v, %v (by %q)", out, err, f.by)
	}
	if out, err = api.setBy(ctx, in, false, "alice"); err != nil || out.Body.Skill.SwitchedOff {
		t.Fatalf("switch on = %+v, %v", out, err)
	}
	// Not inherited (own, other organization, shadowed, unknown): 404.
	f.notInh = true
	for _, off := range []bool{true, false} {
		if _, err := api.setBy(ctx, in, off, "alice"); statusOf(err) != 404 {
			t.Errorf("off=%v of a skill not inherited = %v, want 404", off, err)
		}
	}
	f.notInh = false
	if _, err := api.setBy(ctx, &ProjectSkillOverrideInput{ProjectID: proj, SkillID: "x"}, true, "alice"); statusOf(err) != 404 {
		t.Errorf("a bad skill id = %v", err)
	}
	f.switchErr = errors.New("boom")
	if _, err := api.setBy(ctx, in, true, "alice"); statusOf(err) != 500 {
		t.Errorf("store failure = %v", err)
	}
	// The bundle download: a skill of the set, with the headers; a switched-off
	// or unknown one is 404.
	b, err := api.Bundle(ctx, &ProjectEffectiveSkillBundleInput{ProjectID: proj, SkillID: skA})
	if err != nil || string(b.Body) != "zip-pdf" || b.ContentType != "application/zip" || b.XContentTypeOptions != "nosniff" ||
		b.ContentDisposition != `attachment; filename="pdf.zip"` || b.ContentLength != "7" {
		t.Fatalf("bundle = %+v, %v", b, err)
	}
	f.off = map[pgtype.UUID]bool{mustUUID(t, skA): true}
	for _, id := range []string{skA, skC, "x"} {
		if _, err := api.Bundle(ctx, &ProjectEffectiveSkillBundleInput{ProjectID: proj, SkillID: id}); statusOf(err) != 404 {
			t.Errorf("bundle of %s = %v, want 404", id, err)
		}
	}
	f.off = nil
	// No signed-in user: 403 and nothing changes.
	f.switchErr = nil
	f.off = nil
	if _, err := api.PutOverride(ctx, in); statusOf(err) != 403 || len(f.off) != 0 {
		t.Errorf("no session = %v, off %v", err, f.off)
	}
}

// At most skillMaxInFlight bundle reads run at once per run; one more is
// answered busy and reads nothing.
// Kills: the cap removed (assertion: the fifth is read).
func TestSkillFetchInFlightCap(t *testing.T) {
	src := newFakeSkills()
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	src.fetchFn = func(string) error { <-release; return nil }
	// A safety valve, so a missing cap shows as an assertion, not a hang.
	time.AfterFunc(3*time.Second, func() { once.Do(func() { close(release) }) })
	rig := newMCPRig(t)
	_, s := rig.skillRun(t, false, src, src.set)
	for i := 0; i < skillMaxInFlight; i++ {
		s.send(skillFetchMsg("h"+string(rune('0'+i)), skA))
	}
	waitUntil(t, "the reads to start", func() bool { return len(src.fetchedIDs()) == skillMaxInFlight })
	s.send(skillFetchMsg("over", skA))
	res := s.waitSkill(t, "over")
	if res.GetError() != skillBusyText || len(src.fetchedIDs()) != skillMaxInFlight {
		t.Errorf("the extra fetch = %+v, reads %d", res, len(src.fetchedIDs()))
	}
	once.Do(func() { close(release) })
	s.waitSkill(t, "h0")
}

// A child on the coder profile (IMM-2883) is given no skills: not at launch,
// not by dispatch, and not on resume; a default launch of the same plan has
// them.
// Kills: dropping `|| p.profile.set()` in launchSkillsOf (assertions in all
// three places: launch, dispatch, resume).
func TestCoderProfileGetsNoSkills(t *testing.T) {
	t.Parallel()
	src := newFakeSkills()

	// Launch: the plan carries skills, the profile drops them, and a fetch for
	// one is refused as outside the (empty) set.
	rig := newMCPRig(t)
	rig.runner.skills = src
	run := func(profile launchProfile) *fakeLabSession {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		p := labPlan{
			cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
			env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
			secret:  []byte(convSecret),
			harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
			skills:  src.set, profile: profile,
		}
		r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1}, p, "go", nil)
		if err != nil {
			t.Fatal(err)
		}
		rig.hello(t, r)
		return rig.sessionOf(t, r)
	}
	coder := run(launchProfile{Name: "coder"})
	if v, ok := coder.spec.Env[SkillsEnv]; ok {
		t.Errorf("a coder launch was given %s = %q", SkillsEnv, v)
	}
	coder.send(skillFetchMsg("c1", skA))
	if res := coder.waitSkill(t, "c1"); res.GetErrorKind() != harnessv1.SkillErrorKind_SKILL_ERROR_KIND_NOT_IN_SET {
		t.Errorf("a coder session's fetch = %+v", res)
	}
	if got := skillEnvOf(t, run(launchProfile{}).spec.Env); len(got) != 2 {
		t.Errorf("a default launch has %+v, want both skills", got)
	}

	// Dispatch: a child asked for the coder profile gets none although its
	// parent launched with some.
	d := newDispatchAPIRig(t, nil)
	d.db.mu.Lock()
	d.db.effProfiles = []sqlc.ListEffectiveProfilesRow{{Name: "coder", Tier: "install"}}
	d.db.mu.Unlock()
	d.api.WithSkills(src)
	d.api.runner.mu.Lock()
	parent := d.api.runner.active[d.parent.ID]
	d.api.runner.mu.Unlock()
	parent.skills = src.set
	d.ps.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
		DispatchRequested: &harnessv1.DispatchRequested{RequestId: "d1", ToolCallId: "tool-d1", Prompt: "work", Profile: "coder"}}})
	if res := d.ps.waitResult(t, "d1"); res.GetError() != "" {
		t.Fatalf("dispatch = %+v", res)
	}
	if child := d.launcher.all()[1]; child.spec.Env[ProfileEnv] != "coder" || child.spec.Env[SkillsEnv] != "" {
		t.Errorf("coder child env: profile %q, skills %q", child.spec.Env[ProfileEnv], child.spec.Env[SkillsEnv])
	}

	// Resume: an interrupted coder child comes back with none, a child with no
	// profile with the project's.
	for profile, want := range map[string]int{"coder": 0, "": 2} {
		r := newConvAPIRig(t, nil)
		r.api.WithSkills(src)
		cid, id := r.queueOn(t, "left queued")
		launches := len(r.launcher.all())
		r.db.mu.Lock()
		row := r.db.convs[id]
		row.SingleReply, row.Status = true, SessionInterrupted
		r.db.convs[id] = row
		if profile != "" {
			r.db.profiles = map[pgtype.UUID]sqlc.SessionProfile{id: {SessionID: id, Profile: profile}}
		}
		r.db.mu.Unlock()
		if got := r.api.resumeQueued(cid); got != resumeSettled {
			t.Fatalf("resume of %q = %v", profile, got)
		}
		waitUntil(t, "relaunched", func() bool { return len(r.launcher.all()) == launches+1 })
		if got := skillEnvOf(t, r.launcher.all()[launches].spec.Env); len(got) != want {
			t.Errorf("profile %q relaunched with %d skills, want %d", profile, len(got), want)
		}
	}
}

// A re-upload between the launch and the fetch: the fetch serves the CURRENT
// bundle with its CURRENT digest, which differs from the launched one, so the
// harness (which compares against HUDDLE_SKILLS) can see it changed. No
// versions are kept.
// Kills: the answer carrying the launched digest or the launched bytes
// (assertion).
func TestSkillFetchAfterReupload(t *testing.T) {
	src := newFakeSkills()
	rig := newMCPRig(t)
	_, s := rig.skillRun(t, false, src, src.set)
	launched := skillEnvOf(t, s.spec.Env)[0].SHA256
	src.mu.Lock()
	src.bundles[skA] = skills.Fetched{Bundle: []byte("zip-a-v2"), SHA256: []byte{9, 9, 9}}
	src.mu.Unlock()
	s.send(skillFetchMsg("r1", skA))
	res := s.waitSkill(t, "r1")
	if string(res.GetBundle()) != "zip-a-v2" || hex.EncodeToString(res.GetSha256()) != "090909" || hex.EncodeToString(res.GetSha256()) == launched {
		t.Errorf("fetch after a re-upload = %+v (launched digest %s)", res, launched)
	}
}

// A harness's SkillsLoaded report (IMM-2879) is logged with its fixed reasons
// and never stops the loop: the next message is still served.
// Kills: the report left to handle() (assertion: the skipped skill is never
// logged); the warn dropped (assertion).
func TestSkillsLoadedIsLoggedAndTheRunGoesOn(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	(&sessionRun{log: zap.New(core)}).noteSkillsLoaded(&harnessv1.SkillsLoaded{
		Loaded:  []string{"pdf"},
		Skipped: []*harnessv1.SkillSkipped{{SkillId: skB, Name: "docx", Reason: "hash_mismatch"}},
	})
	warns := logs.FilterMessage("session: the harness skipped a skill").All()
	if len(warns) != 1 || warns[0].ContextMap()["name"] != "docx" || warns[0].ContextMap()["reason"] != "hash_mismatch" {
		t.Fatalf("skipped logs = %+v", warns)
	}
	if n := logs.FilterMessage("session: the harness loaded skills").Len(); n != 1 {
		t.Fatalf("loaded logs = %d, want 1", n)
	}

	src := newFakeSkills()
	rig := newMCPRig(t)
	_, s := rig.skillRun(t, false, src, src.set)
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_SkillsLoaded{SkillsLoaded: &harnessv1.SkillsLoaded{Loaded: []string{"pdf"}}}})
	s.send(skillFetchMsg("after", skA))
	if res := s.waitSkill(t, "after"); res.GetError() != "" {
		t.Errorf("a fetch after a report = %+v", res)
	}
}
