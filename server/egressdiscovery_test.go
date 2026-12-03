package server

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/egress"
)

const egressProject = "0b6c2a1e-6c8f-4a52-9a43-3f1d2e7c9b10"

// egressProjectsFake has one project, egressProject, or fails with err.
type egressProjectsFake struct{ err error }

func (f egressProjectsFake) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	if f.err != nil {
		return sqlc.Project{}, f.err
	}
	if uuidString(id) != egressProject {
		return sqlc.Project{}, pgx.ErrNoRows
	}
	return sqlc.Project{ID: id}, nil
}

type egressSourceFake struct {
	nss []egress.Namespace
	err error
}

func (f egressSourceFake) Namespaces() ([]egress.Namespace, error) { return f.nss, f.err }

func egressAPI(projects egressProjects, source EgressDiscoverySource) *EgressDiscoveryAPI {
	a := NewEgressDiscoveryAPI(nil, source, nil)
	a.projects = projects
	return a
}

func discovered(t *testing.T, a *EgressDiscoveryAPI, project string) ([]DiscoveredNamespace, error) {
	t.Helper()
	out, err := a.Discovered(context.Background(), &EgressDiscoveredInput{ProjectID: project})
	if err != nil {
		return nil, err
	}
	return out.Body.Namespaces, nil
}

// TestEgressDiscoveredMediaThroughTheInformers runs the route over
// egress.Discovery and a fake cluster holding the media namespace as
// measured on 2026-11-19 (tv by its numeric targetPort with no
// containerPort, seerr by its named one, jellyfin on the host network): the
// done criterion of IMM-2462.
func TestEgressDiscoveredMediaThroughTheInformers(t *testing.T) {
	t.Parallel()
	tcp := corev1.ProtocolTCP
	svc := func(name string, port int32, target intstr.IntOrString) *corev1.Service {
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "media", Name: name},
			Spec: corev1.ServiceSpec{Selector: map[string]string{"app.kubernetes.io/name": name},
				Ports: []corev1.ServicePort{{Name: "http", Port: port, Protocol: tcp, TargetPort: target}}}}
	}
	slice := func(name string, port int32, addr string) *discoveryv1.EndpointSlice {
		pn := "http"
		return &discoveryv1.EndpointSlice{
			ObjectMeta:  metav1.ObjectMeta{Namespace: "media", Name: name + "-x", Labels: map[string]string{discoveryv1.LabelServiceName: name, discoveryv1.LabelManagedBy: "endpointslice-controller.k8s.io"}},
			AddressType: discoveryv1.AddressTypeIPv4,
			Ports:       []discoveryv1.EndpointPort{{Name: &pn, Port: &port, Protocol: &tcp}},
			Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{addr}}},
		}
	}
	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "media"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "192.168.77.10"}}}},
		svc("tv", 8989, intstr.FromInt32(8989)), slice("tv", 8989, "10.244.0.11"),
		svc("movies", 7878, intstr.FromInt32(7878)), slice("movies", 7878, "10.244.0.12"),
		svc("lidarr", 8686, intstr.FromInt32(8686)), slice("lidarr", 8686, "10.244.0.13"),
		svc("seerr", 5055, intstr.FromString("http")), slice("seerr", 5055, "10.244.0.14"),
		svc("jellyfin", 8096, intstr.FromInt32(8096)), slice("jellyfin", 8096, "192.168.77.10"),
	)
	d := egress.New(client, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.Start(ctx)
	a := egressAPI(egressProjectsFake{}, d)
	var got []DiscoveredNamespace
	deadline := time.Now().Add(loadFactor * 10 * time.Second)
	for {
		var err error
		got, err = discovered(t, a, egressProject)
		if err == nil {
			break
		}
		if statusOf(err) != 503 || time.Now().After(deadline) {
			t.Fatalf("Discovered = %v, want an answer once discovery has synced", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	ok := func(port int32) []DiscoveredPort {
		return []DiscoveredPort{{Name: "http", Port: port, Protocol: "TCP", TargetPort: port, Selectable: true}}
	}
	want := []DiscoveredNamespace{{Name: "media", Services: []DiscoveredService{
		{Name: "jellyfin", Type: "ClusterIP", Ports: []DiscoveredPort{{Name: "http", Port: 8096, Protocol: "TCP", TargetPort: 8096,
			Reason: "host_network", ReasonText: "runs on the host network; a pod selector cannot reach it"}}},
		{Name: "lidarr", Type: "ClusterIP", Ports: ok(8686)},
		{Name: "movies", Type: "ClusterIP", Ports: ok(7878)},
		{Name: "seerr", Type: "ClusterIP", Ports: ok(5055)},
		{Name: "tv", Type: "ClusterIP", Ports: ok(8989)},
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Discovered =\n%+v\nwant\n%+v", got, want)
	}
}

func TestEgressDiscoveredRefusals(t *testing.T) {
	t.Parallel()
	media := []egress.Namespace{{Name: "media", Services: []egress.Service{}}}
	for _, c := range []struct {
		name     string
		projects egressProjects
		source   EgressDiscoverySource
		project  string
		status   int
	}{
		{"unknown project", egressProjectsFake{}, egressSourceFake{nss: media}, "11111111-2222-4333-8444-555555555555", 404},
		{"not a uuid", egressProjectsFake{}, egressSourceFake{nss: media}, "nope", 404},
		{"unknown project, discovery off", egressProjectsFake{}, nil, "11111111-2222-4333-8444-555555555555", 404},
		{"project read fails", egressProjectsFake{err: errors.New("db down")}, egressSourceFake{nss: media}, egressProject, 500},
		{"discovery off", egressProjectsFake{}, nil, egressProject, 503},
		{"not synced", egressProjectsFake{}, egressSourceFake{err: egress.ErrNotSynced}, egressProject, 503},
		{"discovery fails", egressProjectsFake{}, egressSourceFake{err: errors.New("lister broke")}, egressProject, 500},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := discovered(t, egressAPI(c.projects, c.source), c.project)
			if got := statusOf(err); got != c.status {
				t.Errorf("status = %d (%v), want %d", got, err, c.status)
			}
		})
	}
}

// TestEgressDiscoveredKeepsTheFloorOut: a floor namespace from the source
// is dropped by the route too, and an empty answer is an empty list.
func TestEgressDiscoveredKeepsTheFloorOut(t *testing.T) {
	t.Parallel()
	src := egressSourceFake{nss: []egress.Namespace{{Name: "huddle-go-prod", Services: []egress.Service{{Name: "huddle-go-api"}}}, {Name: "media", Services: []egress.Service{}}}}
	got, err := discovered(t, egressAPI(egressProjectsFake{}, src), egressProject)
	if err != nil {
		t.Fatal(err)
	}
	if want := []DiscoveredNamespace{{Name: "media", Services: []DiscoveredService{}}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Discovered = %+v, want only media", got)
	}
	got, err = discovered(t, egressAPI(egressProjectsFake{}, egressSourceFake{}), egressProject)
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("Discovered over nothing = %#v, %v; want an empty, non-nil list", got, err)
	}
}
