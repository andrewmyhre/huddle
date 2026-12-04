package agentdocs

import (
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestContextBudget(t *testing.T) {
	if n := len(Context); n > MaxContextBytes {
		t.Errorf("Context is %d bytes, budget %d", n, MaxContextBytes)
	}
	if n := strings.Count(Context, "\n") + 1; n > MaxContextLines {
		t.Errorf("Context is %d lines, budget %d", n, MaxContextLines)
	}
}

func TestContextNamesTheIndex(t *testing.T) {
	if !strings.Contains(Context, Dir+"/llms.txt") {
		t.Errorf("Context does not name %s/llms.txt", Dir)
	}
}

// pageFiles lists the pages under llms/ and their texts, read from the
// embedded tree the harness image also carries.
func pageFiles(t *testing.T) map[string]string {
	t.Helper()
	ents, err := fs.ReadDir(pages, "pages/llms")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range ents {
		b, err := fs.ReadFile(pages, "pages/llms/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(b)
	}
	return out
}

// The index links every page and only pages that exist, so the two cannot
// drift.
func TestIndexAndPagesAgree(t *testing.T) {
	files := pageFiles(t)
	links := regexp.MustCompile(`\]\(llms/([a-z0-9-]+\.md)\)`).FindAllStringSubmatch(Index(), -1)
	linked := map[string]bool{}
	for _, m := range links {
		linked[m[1]] = true
		if _, ok := files[m[1]]; !ok {
			t.Errorf("index links llms/%s, which does not exist", m[1])
		}
	}
	for n := range files {
		if !linked[n] {
			t.Errorf("page %s is not in the index", n)
		}
	}
	if len(linked) == 0 {
		t.Fatal("index links no page")
	}
}

// The agent is told nothing false about freshness, LAN hosts or the issue
// tracker: the file is as of the session's start, no LAN host is reachable
// today, and no issue number is named.
func TestWordingStaysTrue(t *testing.T) {
	all := Context + Index()
	for _, p := range pageFiles(t) {
		all += p
	}
	for _, bad := range []string{"current configuration", "kept current", "#458", "#459", "never see it", "Only it outlives"} {
		if strings.Contains(all, bad) {
			t.Errorf("the agent docs say %q", bad)
		}
	}
	for _, want := range []string{"as of its start", "update live", "LAN hosts are reachable only if session.md lists a custom network rule", "$HOME", "provider credential"} {
		if !strings.Contains(all, want) && !strings.Contains(all, strings.ReplaceAll(want, "its start", "start")) {
			t.Errorf("the agent docs lack %q", want)
		}
	}
	if !strings.Contains(SessionFile, "session.md") || !strings.Contains(RenderSession(SessionFacts{}), "as of its start") || !strings.Contains(RenderSession(SessionFacts{}), "MCP servers update live") {
		t.Error("session.md is not marked as of the session's start")
	}
}

func TestNoDashes(t *testing.T) {
	all := Context + Index()
	for _, p := range pageFiles(t) {
		all += p
	}
	if strings.ContainsAny(all, "–—") {
		t.Error("an em or en dash is in the agent docs")
	}
}

// The harness image carries the same tree the API serves.
func TestDockerfileCopiesPages(t *testing.T) {
	b, err := os.ReadFile("../deploy/harness-claude.Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	want := "COPY agentdocs/pages/ " + Dir + "/"
	if !strings.Contains(string(b), want) {
		t.Errorf("harness-claude.Dockerfile lacks %q", want)
	}
}

// The pages cite UI tabs and numbers that live elsewhere in the repo. These
// checks fail when one of those sources moves and the pages do not.
func TestPagesAgreeWithTheirSources(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	all := Context + Index()
	for _, p := range pageFiles(t) {
		all += p
	}
	tabs := read("../ui/src/lib/components/settingsTabs.ts")
	for _, label := range []string{"Network", "Secrets", "MCP servers", "Instructions"} {
		if !strings.Contains(tabs, "label: '"+label+"'") {
			t.Errorf("the UI has no %q project tab", label)
		}
		if !strings.Contains(all, label+" tab") {
			t.Errorf("the pages never name the %s tab", label)
		}
	}
	if !strings.Contains(read("../docs/files.md"), "25 MiB a file") || !strings.Contains(all, "25 MiB a file") {
		t.Error("the upload limit differs between docs/files.md and the files page")
	}
	if !strings.Contains(read("../docs/roles.md"), "TCP 80 and 443") || !strings.Contains(all, "TCP 80 and 443") {
		t.Error("the internet egress ports differ between docs/roles.md and the network page")
	}
	if !strings.Contains(read("../docs/mcp-servers.md"), "mcp__<server>__<tool>") || !strings.Contains(all, "mcp__<server>__<tool>") {
		t.Error("the MCP tool naming differs between docs/mcp-servers.md and the mcp page")
	}
}

// The always-on block tells the agent it can link a file, using the base
// session.md gives, so the agent finds the link form without reading more.
func TestContextLinksFiles(t *testing.T) {
	for _, want := range []string{"Link to files", "&file=<URL-encoded path relative to /workspace>"} {
		if !strings.Contains(Context, want) {
			t.Errorf("Context lacks %q", want)
		}
	}
}

// session.md's "Link to files" line carries this project's slug and its
// organization's, as the project page's canonical link (IMM-2779).
func TestSessionContextLinkToFiles(t *testing.T) {
	got := RenderSession(SessionFacts{Project: "Research", SessionID: "s1", ProjectSlug: "research", OrgSlug: "acme"})
	want := "- Link to files: /projects/research?tab=files&org=acme. Add &file=<path relative to /workspace, e.g. docs/a.md, URL-encoded>"
	if !strings.Contains(got, want) {
		t.Errorf("session.md lacks %q:\n%s", want, got)
	}
	if !strings.Contains(got, "&path=<folder relative to /workspace, URL-encoded>") {
		t.Errorf("session.md does not explain the folder form:\n%s", got)
	}
	if got := RenderSession(SessionFacts{ProjectSlug: "research"}); !strings.Contains(got, "- Link to files: /projects/research?tab=files. ") {
		t.Errorf("without an organization the link must omit org:\n%s", got)
	}
	if got := RenderSession(SessionFacts{Project: "Research"}); strings.Contains(got, "Link to files") {
		t.Errorf("no slug, no link line:\n%s", got)
	}
}

// TestSessionServicesListed (IMM-2911): reachable Services are grouped by
// namespace with the full DNS name, each port with its number, protocol and
// name where set, and the hint to use the full name is there.
func TestSessionServicesListed(t *testing.T) {
	got := RenderSession(SessionFacts{Services: []ServiceFact{
		{Namespace: "media", Name: "lidarr", Ports: []PortFact{{Name: "http", Port: 8686, Protocol: "TCP"}}},
		{Namespace: "media", Name: "navidrome", Ports: []PortFact{{Port: 4533, Protocol: "TCP"}, {Name: "dns", Port: 53, Protocol: "UDP"}}},
		{Namespace: "tools", Name: "wiki", Ports: []PortFact{{Port: 80, Protocol: "TCP"}}},
	}})
	for _, want := range []string{
		"full DNS name",
		"the short name does not resolve from another namespace",
		"  - namespace media:\n    - lidarr.media.svc.cluster.local: 8686/TCP (http)\n    - navidrome.media.svc.cluster.local: 4533/TCP, 53/UDP (dns)\n",
		"  - namespace tools:\n    - wiki.tools.svc.cluster.local: 80/TCP\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "namespace media:") != 1 {
		t.Errorf("namespace heading repeated:\n%s", got)
	}
	if strings.Contains(got, "more Services") {
		t.Errorf("a short list says there are more:\n%s", got)
	}
	if none := RenderSession(SessionFacts{}); strings.Contains(none, "svc.cluster.local") || strings.Contains(none, "full DNS name") {
		t.Errorf("no Services but the file lists some:\n%s", none)
	}
}

// TestSessionServicesCap: at most MaxListedServices are listed, the first in
// order, and the rest are counted. Kills: no cap (all listed), an off-by-one
// cap, a wrong count.
func TestSessionServicesCap(t *testing.T) {
	var svcs []ServiceFact
	for i := 0; i < MaxListedServices+7; i++ {
		svcs = append(svcs, ServiceFact{Namespace: "ns", Name: fmt.Sprintf("s%03d", i), Ports: []PortFact{{Port: 80, Protocol: "TCP"}}})
	}
	got := RenderSession(SessionFacts{Services: svcs})
	if n := strings.Count(got, "\n    - s"); n != MaxListedServices {
		t.Errorf("listed %d Services, want %d", n, MaxListedServices)
	}
	last := fmt.Sprintf("s%03d.ns.svc", MaxListedServices-1)
	if !strings.Contains(got, last) || strings.Contains(got, fmt.Sprintf("s%03d.ns.svc", MaxListedServices)) {
		t.Errorf("the cap cut in the wrong place (want %s last):\n%s", last, got)
	}
	if !strings.Contains(got, "and 7 more Services") {
		t.Errorf("no count of the rest:\n%s", got)
	}
	exact := RenderSession(SessionFacts{Services: svcs[:MaxListedServices]})
	if strings.Contains(exact, "more Services") {
		t.Errorf("a list exactly at the cap says there are more")
	}
	if one := RenderSession(SessionFacts{Services: svcs[:MaxListedServices+1]}); !strings.Contains(one, "and 1 more Services") || strings.Contains(one, fmt.Sprintf("s%03d.ns.svc", MaxListedServices)) {
		t.Errorf("one past the cap is not cut:\n%s", one)
	}
	if len(got) > 16*1024 {
		t.Errorf("a capped list is %d bytes", len(got))
	}
}

// Clone shares nothing: changing the copy's Services leaves the original.
func TestSessionFactsCloneServices(t *testing.T) {
	f := SessionFacts{Services: []ServiceFact{{Namespace: "a", Name: "b", Ports: []PortFact{{Port: 1, Protocol: "TCP"}}}}}
	c := f.Clone()
	c.Services[0].Ports[0].Port = 2
	c.Services[0].Name = "x"
	if f.Services[0].Ports[0].Port != 1 || f.Services[0].Name != "b" {
		t.Errorf("clone shares Services: %+v", f.Services)
	}
}

// TestSessionServicePortCap: a Service lists at most MaxListedPorts ports and
// counts the rest, and a Service at the cap says nothing extra. Kills: no
// cap, an off-by-one cap, a wrong count.
func TestSessionServicePortCap(t *testing.T) {
	mk := func(n int) string {
		var ports []PortFact
		for i := 0; i < n; i++ {
			ports = append(ports, PortFact{Port: int32(1000 + i), Protocol: "TCP"})
		}
		return RenderSession(SessionFacts{Services: []ServiceFact{{Namespace: "n", Name: "big", Ports: ports}}})
	}
	over := mk(MaxListedPorts + 3)
	if !strings.Contains(over, fmt.Sprintf("%d/TCP", 1000+MaxListedPorts-1)) || strings.Contains(over, fmt.Sprintf("%d/TCP", 1000+MaxListedPorts)) || !strings.Contains(over, "and 3 more ports") {
		t.Errorf("port cap wrong:\n%s", over)
	}
	if exact := mk(MaxListedPorts); strings.Contains(exact, "more ports") || !strings.Contains(exact, fmt.Sprintf("%d/TCP", 1000+MaxListedPorts-1)) {
		t.Errorf("a Service at the cap:\n%s", exact)
	}
	if one := mk(MaxListedPorts + 1); !strings.Contains(one, "and 1 more ports") {
		t.Errorf("one past the cap:\n%s", one)
	}
}

// IMM-2932: every session is told what the stream renders, and that an external image is only a link.
func TestSessionTellsWhatTheStreamRenders(t *testing.T) {
	got := RenderSession(SessionFacts{})
	for _, want := range []string{"GitHub-flavoured Markdown", "![chart](out/chart.png)", "relative to /workspace", "512 KiB", "shown as a link and never loaded"} {
		if !strings.Contains(got, want) {
			t.Errorf("session.md lacks %q:\n%s", want, got)
		}
	}
}

// TestContextTellsKubernetes (IMM-2963): the always-on block says the agent
// runs in a pod, that ambient credentials are used directly with no
// kubeconfig, to try before declining, never to print the token, and where
// the page is; and it still fits the budget. Kills: the line dropped, a
// clause dropped.
func TestContextTellsKubernetes(t *testing.T) {
	for _, want := range []string{"you run in a pod", "If session.md lists Kubernetes access", "no kubeconfig", "before saying you cannot", "Never print the token", "llms/kubernetes.md"} {
		if !strings.Contains(Context, want) {
			t.Errorf("Context lacks %q", want)
		}
	}
	if !strings.Contains(Index(), "(llms/kubernetes.md)") {
		t.Error("the index does not link the Kubernetes page")
	}
}

const kubeSubject = "system:serviceaccount:agents:proj-p1"

// With bindings: the subject, the token path, each namespace and role, the
// check command and the logs example, and a cluster-wide binding.
func TestSessionKubeBindingsListed(t *testing.T) {
	got := RenderSession(SessionFacts{KubeAccess: kubeSubject, KubeAPIServer: true, KubeBindings: []KubeBinding{
		{Namespace: "media", Role: "ClusterRole/admin", Binding: "proj-media-agent-admin"},
		{Namespace: "apps", Role: "ClusterRole/view", Binding: "v via group system:serviceaccounts"},
		{Role: "ClusterRole/view", Binding: "everywhere"},
	}})
	for _, want := range []string{
		"- Kubernetes access: you run in a pod as " + kubeSubject + ". Its token is mounted at /var/run/secrets/kubernetes.io/serviceaccount, so kubectl and the API use it with no kubeconfig. Never print the token.\n",
		"  - Roles at launch:\n    - whole cluster: ClusterRole/view (ClusterRoleBinding everywhere)\n    - namespace apps: ClusterRole/view (RoleBinding v via group system:serviceaccounts)\n    - namespace media: ClusterRole/admin (RoleBinding proj-media-agent-admin)\n",
		"a RoleBinding subject must read exactly: kind: ServiceAccount, name: proj-p1, namespace: agents.",
		"adds that RoleBinding to the target namespace's own manifests",
		"`kubectl auth can-i --list -n <namespace>`",
		"`kubectl logs -n <namespace> deploy/<name>`",
		"kubectl is in the coding, ops and media images",
		Dir + "/llms/kubernetes.md",
		"  - The API server is allowed by your network policy.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	// Cluster-wide first, then namespaces in order.
	if strings.Index(got, "namespace media") < strings.Index(got, "namespace apps") {
		t.Errorf("rows are not in namespace order:\n%s", got)
	}
}

// A launch with access but no binding says so, and tells who binds one; a
// launch whose bindings could not be read says that instead and never claims
// "none".
func TestSessionKubeNoBindingsAndUnknown(t *testing.T) {
	none := RenderSession(SessionFacts{KubeAccess: kubeSubject})
	if !strings.Contains(none, "  - Roles: none bound, so you can do only what any authenticated account can. To get more, open a pull request adding a RoleBinding for the subject above to the target namespace's manifests") {
		t.Errorf("no-binding launch:\n%s", none)
	}
	if !strings.Contains(none, "no API server egress rule configured") || strings.Contains(none, "is allowed by your network policy") {
		t.Errorf("without the API server rule the file must warn:\n%s", none)
	}
	unk := RenderSession(SessionFacts{KubeAccess: kubeSubject, KubeBindingsUnknown: true})
	if !strings.Contains(unk, "Roles: could not be read at launch") || strings.Contains(unk, "none bound") {
		t.Errorf("unreadable bindings:\n%s", unk)
	}
}

// No access: one line, none of the Kubernetes guidance.
func TestSessionKubeNoAccess(t *testing.T) {
	got := RenderSession(SessionFacts{KubeBindings: []KubeBinding{{Namespace: "x", Role: "Role/r", Binding: "b"}}})
	if !strings.Contains(got, "- Kubernetes access: none.\n") {
		t.Errorf("no access line:\n%s", got)
	}
	for _, bad := range []string{"kubectl", "token", "Roles", "RoleBinding subject"} {
		if strings.Contains(got, bad) {
			t.Errorf("a launch with no access says %q:\n%s", bad, got)
		}
	}
}

// At most MaxListedKubeBindings are listed and the rest counted. Kills: no
// cap, an off-by-one, a wrong count.
func TestSessionKubeBindingsCap(t *testing.T) {
	var bs []KubeBinding
	for i := 0; i < MaxListedKubeBindings+3; i++ {
		bs = append(bs, KubeBinding{Namespace: fmt.Sprintf("n%03d", i), Role: "ClusterRole/view", Binding: "b"})
	}
	got := RenderSession(SessionFacts{KubeAccess: kubeSubject, KubeBindings: bs})
	if n := strings.Count(got, "\n    - namespace n"); n != MaxListedKubeBindings {
		t.Errorf("listed %d bindings, want %d", n, MaxListedKubeBindings)
	}
	if !strings.Contains(got, "    - and 3 more bindings\n") {
		t.Errorf("the rest are not counted:\n%s", got)
	}
}

// The render has fields for names only: whatever a token looks like, it can
// reach session.md only through a field a caller fills, and the render never
// reads the token file. The text names the path, never a JWT.
func TestSessionKubeNeverCarriesATokenValue(t *testing.T) {
	got := RenderSession(SessionFacts{KubeAccess: kubeSubject, KubeAPIServer: true, KubeBindings: []KubeBinding{{Namespace: "m", Role: "ClusterRole/admin", Binding: "b"}}})
	if regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}`).MatchString(got + Context) {
		t.Errorf("a JWT-shaped value is in the session file:\n%s", got)
	}
	if strings.Contains(got, "Bearer ") {
		t.Errorf("an Authorization header is in session.md:\n%s", got)
	}
	// The mounted path is the one the kube driver mounts.
	b, err := os.ReadFile("../harness/runtime/kube/kubeaccess.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `TokenMountPath = "`+KubeTokenDir+`"`) {
		t.Errorf("KubeTokenDir %s is not the driver's TokenMountPath", KubeTokenDir)
	}
}

// The page's claims agree with the code and the images: kubectl is in the
// three images it names and not in the stock harness image, and the
// ServiceAccount token path and one-hour life are the driver's.
func TestKubernetesPageAgreesWithItsSources(t *testing.T) {
	page := pageFiles(t)["kubernetes.md"]
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, img := range []string{"coding", "ops", "media"} {
		if !strings.Contains(read("../docker/"+img+"/Dockerfile"), "kubectl") {
			t.Errorf("docker/%s/Dockerfile has no kubectl but the page says it does", img)
		}
	}
	if strings.Contains(strings.ToLower(read("../deploy/harness-claude.Dockerfile")), "kubectl") {
		t.Error("the stock harness image now has kubectl: update the page's No kubectl line")
	}
	// The policy the page names is the one the deploy files carry.
	for _, env := range []string{"dev", "prod"} {
		if !strings.Contains(read("../deploy/"+env+"/agents-apiserver-cnp.yaml"), "name: harness-apiserver-egress") {
			t.Errorf("deploy/%s/agents-apiserver-cnp.yaml no longer defines harness-apiserver-egress", env)
		}
	}
	kube := read("../harness/runtime/kube/kubeaccess.go")
	if !strings.Contains(page, KubeTokenDir) || !strings.Contains(kube, KubeTokenDir) {
		t.Error("the token path differs between the page and the driver")
	}
	if !strings.Contains(kube, "TokenExpirySeconds = 3600") || !strings.Contains(page, "valid for one hour") {
		t.Error("the token lifetime differs between the page and the driver")
	}
	for _, want := range []string{
		"kubectl auth can-i --list -n <namespace>", "no kubeconfig", "Never print the token",
		"## When you lack access", "kubectl get applications.argoproj.io -A", "spec.source.repoURL", "name: view",
		"namespace: <your ServiceAccount namespace, from session.md>", "must not try",
		"curl -sk -m 5 https://$KUBERNETES_SERVICE_HOST/version", "harness-apiserver-egress",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

// An unparseable subject names no RoleBinding subject rather than a wrong one.
func TestSessionKubeSubjectMustParse(t *testing.T) {
	for _, sub := range []string{"sa-p", "system:serviceaccount:agents", "system:serviceaccount::x", "user:a:b:c"} {
		if got := RenderSession(SessionFacts{KubeAccess: sub}); strings.Contains(got, "RoleBinding subject must read") {
			t.Errorf("subject %q produced a RoleBinding subject line:\n%s", sub, got)
		}
	}
}

// IMM-3054: the Integrations section is left out when the launch has none, so
// a session without integrations renders exactly as before, and lists each
// integration in kind order otherwise.
// Kills: always writing the heading (empty case), dropping the sort (order),
// dropping the line text (content), Clone sharing the slice (clone).
func TestSessionIntegrationsSection(t *testing.T) {
	t.Parallel()
	base := SessionFacts{Project: "P", SessionID: "s1"}
	if got := RenderSession(base); strings.Contains(got, "Integrations") {
		t.Errorf("a launch with none has an Integrations section:\n%s", got)
	}
	with := base
	with.Integrations = []IntegrationFact{
		{Kind: "volumes", Name: "Volumes", Line: "mounted volumes: data at /mnt/data."},
		{Kind: "github", Name: "GitHub", Line: "linked repositories: acme/api (/repos/api)."},
		{Kind: "slack", Name: "Slack", Line: "enabled"},
	}
	got := RenderSession(with)
	if !strings.HasPrefix(got, RenderSession(base)) {
		t.Error("the section is not appended to the unchanged rest of the file")
	}
	want := "\n## Integrations\n- GitHub: linked repositories: acme/api (/repos/api).\n- Slack: enabled\n- Volumes: mounted volumes: data at /mnt/data.\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("section = %q, want it to end with %q", got[len(RenderSession(base)):], want)
	}
	c := with.Clone()
	c.Integrations[0].Line = "changed"
	if with.Integrations[0].Line == "changed" {
		t.Error("Clone shares Integrations")
	}
}
