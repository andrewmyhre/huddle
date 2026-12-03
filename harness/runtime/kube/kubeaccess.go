package kube

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/andrewmyhre/huddle/volumes"
)

// A project's Kubernetes API access (IMM-2763): a ServiceAccount per project
// in the agents namespace, named proj-<project id>. Every launch of the project
// runs its pod as it, with a projected token (one hour, rotated, bound to the
// pod and dead with it). Huddle grants it no RBAC: the owner binds roles to
// ServiceAccountSubject by hand, and the driver's own role has no bind or
// escalate. Without a binding the account can do only what every
// authenticated service account can.

// ServiceAccountPrefix starts a project ServiceAccount's name.
const ServiceAccountPrefix = "proj-"

// ServiceAccountName is the project's ServiceAccount: proj-<project id>.
func ServiceAccountName(projectID string) string { return ServiceAccountPrefix + projectID }

// ServiceAccountSubject is the RBAC subject name of the project's
// ServiceAccount in namespace, the string the owner binds roles to.
func ServiceAccountSubject(namespace, projectID string) string {
	return "system:serviceaccount:" + namespace + ":" + ServiceAccountName(projectID)
}

// Namespace is the agents namespace the driver works in.
func (d *Driver) Namespace() string { return d.ns }

// EnsureServiceAccount makes the project's ServiceAccount if it is missing.
// An existing one is left as it is, and no call reads or updates it.
func (d *Driver) EnsureServiceAccount(ctx context.Context, projectID string) error {
	if !volumes.ValidProjectID(projectID) {
		return fmt.Errorf("kube: project id is not a canonical lowercase uuid")
	}
	c, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
		Name:      ServiceAccountName(projectID),
		Namespace: d.ns,
		Labels:    map[string]string{PartOfLabel: PartOfValue, ProjectLabel: projectID},
	}}
	if _, err := d.client.CoreV1().ServiceAccounts(d.ns).Create(c, sa, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("kube: create service account %s: %w", sa.Name, err)
	}
	return nil
}

// RemoveServiceAccount deletes the project's ServiceAccount, which
// invalidates the tokens already issued from it. One that is gone is not an
// error.
func (d *Driver) RemoveServiceAccount(ctx context.Context, projectID string) error {
	if !volumes.ValidProjectID(projectID) {
		return fmt.Errorf("kube: project id is not a canonical lowercase uuid")
	}
	c, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	name := ServiceAccountName(projectID)
	if err := d.client.CoreV1().ServiceAccounts(d.ns).Delete(c, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("kube: delete service account %s: %w", name, err)
	}
	return nil
}

// TokenVolume and TokenMountPath are the project account's token volume: the
// standard place, so kubectl and client libraries find it.
const (
	TokenVolume    = "kube-api-access"
	TokenMountPath = "/var/run/secrets/kubernetes.io/serviceaccount"
	// TokenExpirySeconds is the token's lifetime, rotated by the kubelet.
	TokenExpirySeconds = 3600
)

// kubeAccessPod makes pod run as the project's ServiceAccount with an
// explicit projected token volume: the token (default audience, one hour), the
// cluster CA and the namespace, the same shape the admission plugin injects.
// Automount stays false: the apiserver extends an injected token to about a
// year (--service-account-extend-token-expiration defaults to true), and an
// explicit volume is not extended.
func kubeAccessPod(pod *corev1.Pod, projectID string) {
	pod.Spec.ServiceAccountName = ServiceAccountName(projectID)
	exp := int64(TokenExpirySeconds)
	mode := int32(0o644)
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: TokenVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: &mode,
		Sources: []corev1.VolumeProjection{
			{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{ExpirationSeconds: &exp, Path: "token"}},
			{ConfigMap: &corev1.ConfigMapProjection{
				LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"},
				Items:                []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}},
			}},
			{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{
				{Path: "namespace", FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.namespace"}},
			}}},
		},
	}}})
	c := &pod.Spec.Containers[0]
	c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: TokenVolume, MountPath: TokenMountPath, ReadOnly: true})
}
