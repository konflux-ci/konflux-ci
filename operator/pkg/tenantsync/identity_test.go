/*
Copyright 2025 Konflux CI.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package tenantsync

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const identityTestNS = "tenant-a"

func nn(name string) types.NamespacedName {
	return types.NamespacedName{Name: name, Namespace: identityTestNS}
}

func saSubject(name string) rbacv1.Subject {
	return rbacv1.Subject{Kind: "ServiceAccount", Name: name, Namespace: identityTestNS}
}

func clusterRoleRef(name string) rbacv1.RoleRef {
	return rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: name}
}

func roleRef(name string) rbacv1.RoleRef {
	return rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: name}
}

func hubServiceAccount(name, uid string) *corev1.ServiceAccount {
	auto := false
	return &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: identityTestNS,
			UID:       types.UID(uid),
			Labels:    map[string]string{"konflux.ci/component": name},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "appstudio.redhat.com/v1alpha1",
				Kind:       "Component",
				Name:       "comp",
				UID:        "component-uid",
			}},
		},
		AutomountServiceAccountToken: &auto,
		ImagePullSecrets:             []corev1.LocalObjectReference{{Name: "pull-secret"}},
		Secrets:                      []corev1.ObjectReference{{Name: "hub-token"}},
	}
}

func runnerBinding(name, uid string, ref rbacv1.RoleRef, subjects ...rbacv1.Subject) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: identityTestNS, UID: types.UID(uid)},
		RoleRef:    ref,
		Subjects:   subjects,
	}
}

func jobsRole(uid string) *rbacv1.Role {
	return &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Name:      IntegrationRunnerJobsRoleName,
			Namespace: identityTestNS,
			UID:       types.UID(uid),
		},
		Rules: IntegrationRunnerJobRules(),
	}
}

func runnerClusterRoles() []client.Object {
	names := []string{
		BuildRunnerClusterRoleName,
		IntegrationRunnerClusterRoleName,
		IntegrationRunnerJobsClusterRoleName,
	}
	out := make([]client.Object, 0, len(names))
	for _, name := range names {
		out = append(out, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}})
	}
	return out
}

func newSpokeClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	return newClient(t, append(runnerClusterRoles(), objs...)...)
}

func TestSelectPipelineIdentitiesSkipsUsersAndDefault(t *testing.T) {
	g := gomega.NewWithT(t)
	ns := "tenant-a"
	sas := []corev1.ServiceAccount{
		*hubServiceAccount("build-pipeline-comp", "sa-comp"),
		*hubServiceAccount("custom-task-sa", "sa-custom"),
		*hubServiceAccount(IntegrationRunnerServiceAccountName, "sa-int"),
		*hubServiceAccount("release-pipeline", "sa-rel"),
		*hubServiceAccount(DefaultServiceAccountName, "sa-default"),
	}
	roles := []rbacv1.Role{
		*jobsRole("role-jobs"),
		{ObjectMeta: metav1.ObjectMeta{Name: "unrelated", Namespace: ns, UID: "role-other"}},
	}
	rbs := []rbacv1.RoleBinding{
		*runnerBinding("konflux-pipelines-runner-bindings", "rb-build",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject("build-pipeline-comp"),
			saSubject("custom-task-sa")),
		*runnerBinding(IntegrationRunnerServiceAccountName, "rb-int",
			clusterRoleRef(IntegrationRunnerClusterRoleName),
			saSubject(IntegrationRunnerServiceAccountName)),
		*runnerBinding(IntegrationRunnerJobsRoleName, "rb-jobs",
			roleRef(IntegrationRunnerJobsRoleName),
			saSubject(IntegrationRunnerServiceAccountName)),
		*runnerBinding("authenticated-konflux-maintainer", "rb-user",
			clusterRoleRef("konflux-maintainer-user-actions"),
			rbacv1.Subject{Kind: "Group", Name: "system:authenticated", APIGroup: "rbac.authorization.k8s.io"}),
	}

	gotSAs, gotRBs, problems := selectPipelineIdentities(ns, sas, roles, rbs)
	g.Expect(problems).To(gomega.BeEmpty())
	g.Expect(namesOfSA(gotSAs)).To(gomega.ConsistOf(
		"build-pipeline-comp", "custom-task-sa", IntegrationRunnerServiceAccountName))
	g.Expect(namesOfRB(gotRBs)).To(gomega.ConsistOf(
		"konflux-pipelines-runner-bindings",
		IntegrationRunnerServiceAccountName,
		IntegrationRunnerJobsRoleName))
	for i := range gotRBs {
		if gotRBs[i].Name != IntegrationRunnerJobsRoleName {
			continue
		}
		g.Expect(gotRBs[i].RoleRef.Kind).To(gomega.Equal("ClusterRole"))
		g.Expect(gotRBs[i].RoleRef.Name).To(gomega.Equal(IntegrationRunnerJobsClusterRoleName))
	}
}

func TestSyncCopiesPipelineIdentitiesAndSkipsSecrets(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := "tenant-a"
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "pull-secret", Namespace: ns}}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubLQ(ns, "pipelines-queue", "lq-1", "cq", ""),
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
		hubServiceAccount("build-pipeline-override", "sa-over"),
		hubServiceAccount(IntegrationRunnerServiceAccountName, "sa-int"),
		hubServiceAccount("release-pipeline", "sa-rel"),
		jobsRole("role-jobs"),
		&rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: "not-copied", Namespace: ns, UID: "role-no"}},
		runnerBinding("konflux-pipelines-runner-bindings", "rb-build",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject("build-pipeline-comp"),
			saSubject("build-pipeline-override")),
		runnerBinding(IntegrationRunnerServiceAccountName, "rb-int",
			clusterRoleRef(IntegrationRunnerClusterRoleName),
			saSubject(IntegrationRunnerServiceAccountName)),
		runnerBinding(IntegrationRunnerJobsRoleName, "rb-jobs",
			roleRef(IntegrationRunnerJobsRoleName),
			saSubject(IntegrationRunnerServiceAccountName)),
		runnerBinding("authenticated-konflux-maintainer", "rb-user",
			clusterRoleRef("konflux-maintainer-user-actions"),
			rbacv1.Subject{Kind: "Group", Name: "system:authenticated"}),
		secret,
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var comp corev1.ServiceAccount
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "build-pipeline-comp", Namespace: ns}, &comp)).To(gomega.Succeed())
	g.Expect(comp.OwnerReferences).To(gomega.BeEmpty())
	g.Expect(comp.Secrets).To(gomega.BeEmpty())
	g.Expect(comp.ImagePullSecrets).To(gomega.Equal([]corev1.LocalObjectReference{{Name: "pull-secret"}}))
	g.Expect(comp.AutomountServiceAccountToken).To(gomega.HaveValue(gomega.BeFalse()))
	g.Expect(comp.Labels).To(gomega.HaveKeyWithValue("konflux.ci/component", "build-pipeline-comp"))
	g.Expect(comp.Annotations[AnnotationManagedBy]).To(gomega.Equal(ManagedByValue))
	g.Expect(comp.Annotations[AnnotationSourceHub]).To(gomega.Equal("hub-1"))
	g.Expect(comp.Annotations[AnnotationSourceServiceAccountUID]).To(gomega.Equal("sa-comp"))

	g.Expect(spoke.Get(ctx, nn("build-pipeline-override"), &corev1.ServiceAccount{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, nn(IntegrationRunnerServiceAccountName), &corev1.ServiceAccount{})).To(gomega.Succeed())
	err := spoke.Get(ctx, types.NamespacedName{Name: "release-pipeline", Namespace: ns}, &corev1.ServiceAccount{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "release-pipeline must not be copied: %v", err)
	err = spoke.Get(ctx, types.NamespacedName{Name: "pull-secret", Namespace: ns}, &corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "secrets must not be copied: %v", err)

	var binding rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, nn("konflux-pipelines-runner-bindings"), &binding)).To(gomega.Succeed())
	g.Expect(binding.RoleRef.Name).To(gomega.Equal(BuildRunnerClusterRoleName))
	g.Expect(binding.Subjects).To(gomega.ConsistOf(
		saSubject("build-pipeline-comp"),
		saSubject("build-pipeline-override"),
	))
	g.Expect(binding.Annotations[AnnotationSourceRoleBindingUID]).To(gomega.Equal("rb-build"))

	err = spoke.Get(ctx, nn(IntegrationRunnerJobsRoleName), &rbacv1.Role{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "hub Role must not be copied: %v", err)
	var jobsRB rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, nn(IntegrationRunnerJobsRoleName), &jobsRB)).To(gomega.Succeed())
	g.Expect(jobsRB.RoleRef).To(gomega.Equal(clusterRoleRef(IntegrationRunnerJobsClusterRoleName)))

	err = spoke.Get(ctx, nn("authenticated-konflux-maintainer"), &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "user RoleBinding must not be copied: %v", err)
	err = spoke.Get(ctx, types.NamespacedName{Name: "not-copied", Namespace: ns}, &rbacv1.Role{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "unreferenced Role must not be copied: %v", err)
}

func TestSyncUpdatesSubjectsAndReplacesRoleRef(t *testing.T) {
	g := gomega.NewWithT(t)
	shortNamespaceDeleteWait(t)
	ctx := context.Background()
	ns := "tenant-a"
	binding := runnerBinding("konflux-pipelines-runner-bindings", "rb-build",
		clusterRoleRef(BuildRunnerClusterRoleName),
		saSubject("build-pipeline-comp"))
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
		hubServiceAccount("build-pipeline-override", "sa-over"),
		binding,
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	got := &rbacv1.RoleBinding{}
	g.Expect(hub.Get(ctx, types.NamespacedName{Name: binding.Name, Namespace: ns}, got)).To(gomega.Succeed())
	got.Subjects = append(got.Subjects, saSubject("build-pipeline-override"))
	g.Expect(hub.Update(ctx, got)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var spokeRB rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: binding.Name, Namespace: ns}, &spokeRB)).To(gomega.Succeed())
	g.Expect(spokeRB.Subjects).To(gomega.HaveLen(2))
	// Fake client leaves UIDs empty. Stamp one so a delete/recreate is visible.
	spokeRB.UID = "spoke-before-roleref"
	g.Expect(spoke.Update(ctx, &spokeRB)).To(gomega.Succeed())

	g.Expect(hub.Get(ctx, types.NamespacedName{Name: binding.Name, Namespace: ns}, got)).To(gomega.Succeed())
	got.RoleRef = clusterRoleRef(IntegrationRunnerClusterRoleName)
	g.Expect(hub.Update(ctx, got)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: binding.Name, Namespace: ns}, &spokeRB)).To(gomega.Succeed())
	g.Expect(spokeRB.RoleRef.Name).To(gomega.Equal(IntegrationRunnerClusterRoleName))
	g.Expect(spokeRB.Annotations[AnnotationSourceRoleBindingUID]).To(gomega.Equal("rb-build"))
	g.Expect(spokeRB.UID).NotTo(gomega.Equal(types.UID("spoke-before-roleref")))
}

func TestSyncReplacesServiceAccountWhenHubUIDChanges(t *testing.T) {
	g := gomega.NewWithT(t)
	shortNamespaceDeleteWait(t)
	ctx := context.Background()
	ns := "tenant-a"
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("build-pipeline-comp", "sa-old"),
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	var before corev1.ServiceAccount
	g.Expect(spoke.Get(ctx, nn("build-pipeline-comp"), &before)).To(gomega.Succeed())
	before.Secrets = []corev1.ObjectReference{{Name: "spoke-token"}}
	g.Expect(spoke.Update(ctx, &before)).To(gomega.Succeed())

	g.Expect(hub.Delete(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "build-pipeline-comp", Namespace: ns},
	})).To(gomega.Succeed())
	recreated := hubServiceAccount("build-pipeline-comp", "sa-new")
	g.Expect(hub.Create(ctx, recreated)).To(gomega.Succeed())
	// Fake client may ignore a client-supplied UID. Stamp the new UID directly.
	stored := &corev1.ServiceAccount{}
	g.Expect(hub.Get(ctx, types.NamespacedName{Name: "build-pipeline-comp", Namespace: ns}, stored)).To(gomega.Succeed())
	stored.UID = "sa-new"
	g.Expect(hub.Update(ctx, stored)).To(gomega.Succeed())

	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	var got corev1.ServiceAccount
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "build-pipeline-comp", Namespace: ns}, &got)).To(gomega.Succeed())
	g.Expect(got.Annotations[AnnotationSourceServiceAccountUID]).To(gomega.Equal("sa-new"))
	g.Expect(got.Secrets).To(gomega.Equal([]corev1.ObjectReference{{Name: "spoke-token"}}))
}

func TestSyncUpdatesServiceAccountImagePullSecrets(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := "tenant-a"
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	got := &corev1.ServiceAccount{}
	g.Expect(hub.Get(ctx, nn("build-pipeline-comp"), got)).To(gomega.Succeed())
	got.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "new-pull-secret"}}
	g.Expect(hub.Update(ctx, got)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var spokeSA corev1.ServiceAccount
	g.Expect(spoke.Get(ctx, nn("build-pipeline-comp"), &spokeSA)).To(gomega.Succeed())
	g.Expect(spokeSA.ImagePullSecrets).To(gomega.Equal([]corev1.LocalObjectReference{{Name: "new-pull-secret"}}))
	g.Expect(spokeSA.Secrets).To(gomega.BeEmpty())
}

func TestSyncCopiesRegistrySecretRefsOntoSpokeServiceAccount(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"one"}}}`),
	})
	nsPull := registryDockerSecret(ComponentsNamespacePullSecretName, "sec-pull", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"pull"}}}`),
	})
	sa := hubServiceAccount("build-pipeline-comp", "sa-comp")
	sa.Secrets = []corev1.ObjectReference{
		{Name: push.Name, Namespace: ns, UID: push.UID},
		{Name: "hub-token"},
		{Name: nsPull.Name},
	}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubImageRepository(push.Name),
		push, nsPull, sa,
		runnerBinding("konflux-pipelines-runner-bindings", "rb-build",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject(sa.Name)),
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	g.Expect(spoke.Get(ctx, nn(push.Name), &corev1.Secret{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, nn(nsPull.Name), &corev1.Secret{})).To(gomega.Succeed())

	var spokeSA corev1.ServiceAccount
	g.Expect(spoke.Get(ctx, nn(sa.Name), &spokeSA)).To(gomega.Succeed())
	g.Expect(spokeSA.Secrets).To(gomega.ConsistOf(
		corev1.ObjectReference{Name: push.Name},
		corev1.ObjectReference{Name: nsPull.Name},
	))
}

func TestSyncUpdatesServiceAccountRegistrySecretsAndPreservesSpokeToken(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	sa := hubServiceAccount("build-pipeline-comp", "sa-comp")
	sa.Secrets = []corev1.ObjectReference{{Name: push.Name}}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubImageRepository(push.Name),
		push, sa,
		runnerBinding("konflux-pipelines-runner-bindings", "rb-build",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject(sa.Name)),
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var spokeSA corev1.ServiceAccount
	g.Expect(spoke.Get(ctx, nn(sa.Name), &spokeSA)).To(gomega.Succeed())
	spokeSA.Secrets = append(spokeSA.Secrets, corev1.ObjectReference{Name: "spoke-token"})
	g.Expect(spoke.Update(ctx, &spokeSA)).To(gomega.Succeed())

	nsPull := registryDockerSecret(ComponentsNamespacePullSecretName, "sec-pull", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	g.Expect(hub.Create(ctx, nsPull)).To(gomega.Succeed())
	got := &corev1.ServiceAccount{}
	g.Expect(hub.Get(ctx, nn(sa.Name), got)).To(gomega.Succeed())
	got.Secrets = []corev1.ObjectReference{
		{Name: push.Name},
		{Name: nsPull.Name},
		{Name: "hub-token"},
	}
	g.Expect(hub.Update(ctx, got)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	g.Expect(spoke.Get(ctx, nn(sa.Name), &spokeSA)).To(gomega.Succeed())
	g.Expect(spokeSA.Secrets).To(gomega.ConsistOf(
		corev1.ObjectReference{Name: push.Name},
		corev1.ObjectReference{Name: nsPull.Name},
		corev1.ObjectReference{Name: "spoke-token"},
	))
}

func TestSyncLeavesUnmanagedServiceAccountAlone(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := "tenant-a"
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
		hubServiceAccount("build-pipeline-ok", "sa-ok"),
	)
	unmanaged := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "build-pipeline-comp",
			Namespace: ns,
			Labels:    map[string]string{"keep": "yes"},
		},
	}
	spoke := newSpokeClient(t, unmanaged)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("build-pipeline-comp"))

	var got corev1.ServiceAccount
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "build-pipeline-comp", Namespace: ns}, &got)).To(gomega.Succeed())
	g.Expect(got.Annotations[AnnotationManagedBy]).To(gomega.BeEmpty())
	g.Expect(got.Labels).To(gomega.HaveKeyWithValue("keep", "yes"))
	g.Expect(spoke.Get(ctx, nn("build-pipeline-ok"), &corev1.ServiceAccount{})).To(gomega.Succeed())
}

func TestGCDeletesManagedServiceAccountAndKeepsUnmanaged(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := "tenant-a"
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("build-pipeline-keep", "sa-keep"),
		hubServiceAccount("build-pipeline-gone", "sa-gone"),
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	unmanaged := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "build-pipeline-unmanaged", Namespace: ns}}
	g.Expect(spoke.Create(ctx, unmanaged)).To(gomega.Succeed())

	g.Expect(hub.Delete(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "build-pipeline-gone", Namespace: ns},
	})).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	err := spoke.Get(ctx, types.NamespacedName{Name: "build-pipeline-gone", Namespace: ns}, &corev1.ServiceAccount{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "managed ServiceAccount must be deleted: %v", err)
	g.Expect(spoke.Get(ctx, nn("build-pipeline-keep"), &corev1.ServiceAccount{})).To(gomega.Succeed())
	var kept corev1.ServiceAccount
	g.Expect(spoke.Get(ctx, nn("build-pipeline-unmanaged"), &kept)).To(gomega.Succeed())
	g.Expect(kept.Annotations[AnnotationManagedBy]).To(gomega.BeEmpty())
}

func TestHubIdentityListFailureDoesNotDeleteSpokeCopies(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := "tenant-a"
	objects := []client.Object{
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
	}
	hub := newClient(t, objects...)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	scheme := testScheme(t)
	s.Hub = fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*corev1.ServiceAccountList); ok {
				return fmt.Errorf("hub sa list down")
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("list ServiceAccounts"))
	g.Expect(spoke.Get(ctx, nn("build-pipeline-comp"), &corev1.ServiceAccount{})).To(gomega.Succeed())
}

func TestHubIdentityRoleListFailuresDoNotDeleteSpokeCopies(t *testing.T) {
	testCases := []struct {
		name      string
		listType  func(client.ObjectList) bool
		errorText string
	}{
		{
			name:      "role list fails",
			listType:  func(list client.ObjectList) bool { _, ok := list.(*rbacv1.RoleList); return ok },
			errorText: "list Roles",
		},
		{
			name:      "role binding list fails",
			listType:  func(list client.ObjectList) bool { _, ok := list.(*rbacv1.RoleBindingList); return ok },
			errorText: "list RoleBindings",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			ctx := context.Background()
			ns := identityTestNS
			objects := []client.Object{
				kubeSystem("hub-1"),
				tenantNS(ns, "ns-uid"),
				hubServiceAccount("build-pipeline-comp", "sa-comp"),
			}
			hub := newClient(t, objects...)
			spoke := newSpokeClient(t)
			s := &Syncer{
				Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
				Config: Config{HubID: "hub-1", Logger: logr.Discard()},
			}
			g.Expect(s.Sync(ctx)).To(gomega.Succeed())

			s.Hub = fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects...).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						if tc.listType(list) {
							return fmt.Errorf("hub list down")
						}
						return c.List(ctx, list, opts...)
					},
				}).Build()

			err := s.Sync(ctx)
			g.Expect(err).To(gomega.HaveOccurred())
			g.Expect(err.Error()).To(gomega.ContainSubstring(tc.errorText))
			g.Expect(spoke.Get(ctx, nn("build-pipeline-comp"), &corev1.ServiceAccount{})).To(gomega.Succeed())
		})
	}
}

func TestSelectRejectsNonPipelineSubjects(t *testing.T) {
	g := gomega.NewWithT(t)
	ns := identityTestNS
	sas := []corev1.ServiceAccount{
		*hubServiceAccount("build-pipeline-comp", "sa-comp"),
		*hubServiceAccount("custom-task-sa", "sa-custom"),
	}
	rbs := []rbacv1.RoleBinding{
		*runnerBinding("user-on-runner", "rb-user",
			clusterRoleRef(BuildRunnerClusterRoleName),
			rbacv1.Subject{Kind: "User", Name: "alice", APIGroup: "rbac.authorization.k8s.io"}),
		*runnerBinding("cross-ns", "rb-cross",
			clusterRoleRef(BuildRunnerClusterRoleName),
			rbacv1.Subject{Kind: "ServiceAccount", Name: "custom-task-sa", Namespace: "other"}),
		*runnerBinding("mixed", "rb-mixed",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject("build-pipeline-comp"),
			rbacv1.Subject{Kind: "Group", Name: "system:authenticated", APIGroup: "rbac.authorization.k8s.io"}),
	}
	gotSAs, gotRBs, problems := selectPipelineIdentities(ns, sas, nil, rbs)
	g.Expect(problems).To(gomega.BeEmpty())
	g.Expect(namesOfSA(gotSAs)).To(gomega.ConsistOf("build-pipeline-comp"))
	g.Expect(gotRBs).To(gomega.BeEmpty())
}

func TestSyncSkipsBindingUntilServiceAccountExists(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		runnerBinding("custom-binding", "rb-custom",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject("custom-task-sa")),
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	err := spoke.Get(ctx, nn("custom-binding"), &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "binding copied before its ServiceAccount: %v", err)

	g.Expect(hub.Create(ctx, hubServiceAccount("custom-task-sa", "sa-custom"))).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, nn("custom-task-sa"), &corev1.ServiceAccount{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, nn("custom-binding"), &rbacv1.RoleBinding{})).To(gomega.Succeed())
}

func TestSyncRoleRuleMismatchSkipsJobsBindingAndLocalQueue(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	bad := jobsRole("role-bad")
	bad.Rules = append(bad.Rules, rbacv1.PolicyRule{
		APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"},
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubLQ(ns, "pipelines-queue", "lq-1", DefaultSpokeClusterQueue, ""),
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
		bad,
		runnerBinding("konflux-pipelines-runner-bindings", "rb-build",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject("build-pipeline-comp")),
		runnerBinding(IntegrationRunnerJobsRoleName, "rb-jobs",
			roleRef(IntegrationRunnerJobsRoleName),
			saSubject("build-pipeline-comp")),
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("rules do not match"))
	g.Expect(spoke.Get(ctx, nn("build-pipeline-comp"), &corev1.ServiceAccount{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, nn("konflux-pipelines-runner-bindings"), &rbacv1.RoleBinding{})).To(gomega.Succeed())
	err = spoke.Get(ctx, nn(IntegrationRunnerJobsRoleName), &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "jobs binding copied despite rule mismatch: %v", err)
	err = spoke.Get(ctx, types.NamespacedName{Name: "pipelines-queue", Namespace: ns}, &LocalQueue{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "LocalQueue exposed after identity failure: %v", err)
}

func TestSyncReconcilesIdentitiesWhenRegistrySecretCopyFails(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubLQ(ns, "pipelines-queue", "lq-1", DefaultSpokeClusterQueue, ""),
		hubImageRepository("comp-img-push"),
		push,
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
		runnerBinding("konflux-pipelines-runner-bindings", "rb-build",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject("build-pipeline-comp")),
	)
	spoke := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(runnerClusterRoles()...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return fmt.Errorf("create secret refused")
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("create secret refused")))

	g.Expect(spoke.Get(ctx, nn("build-pipeline-comp"), &corev1.ServiceAccount{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, nn("konflux-pipelines-runner-bindings"), &rbacv1.RoleBinding{})).To(gomega.Succeed())

	err = spoke.Get(ctx, nn("comp-img-push"), &corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "registry Secret must not be copied: %v", err)

	err = spoke.Get(ctx, nn(MultiKueueWorkloadRoleBindingName), &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"MultiKueue RoleBinding must be deferred when registry copy fails: %v", err)

	err = spoke.Get(ctx, types.NamespacedName{Name: "pipelines-queue", Namespace: ns}, &LocalQueue{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"LocalQueue must be deferred when registry copy fails: %v", err)
}

func TestSyncContinuesAfterOneServiceAccountCreateFails(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("build-pipeline-ok", "sa-ok"),
		hubServiceAccount("build-pipeline-bad", "sa-bad"),
		runnerBinding("bad-binding", "rb-bad",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject("build-pipeline-bad")),
	)
	spoke := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(runnerClusterRoles()...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if sa, ok := obj.(*corev1.ServiceAccount); ok && sa.Name == "build-pipeline-bad" {
					return fmt.Errorf("create refused")
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("build-pipeline-bad"))
	g.Expect(spoke.Get(ctx, nn("build-pipeline-ok"), &corev1.ServiceAccount{})).To(gomega.Succeed())
	err = spoke.Get(ctx, nn("bad-binding"), &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "binding copied after subject failure: %v", err)
}

func TestSyncContinuesAfterOneRoleBindingCreateFails(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("build-pipeline-bad", "sa-bad"),
		hubServiceAccount("build-pipeline-good", "sa-good"),
		runnerBinding("bad-binding", "rb-bad",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject("build-pipeline-bad")),
		runnerBinding("good-binding", "rb-good",
			clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject("build-pipeline-good")),
	)
	spoke := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(runnerClusterRoles()...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if rb, ok := obj.(*rbacv1.RoleBinding); ok && rb.Name == "bad-binding" {
					return fmt.Errorf("create refused")
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}

	err := s.Sync(ctx)
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("bad-binding"))
	g.Expect(spoke.Get(ctx, nn("build-pipeline-bad"), &corev1.ServiceAccount{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, nn("build-pipeline-good"), &corev1.ServiceAccount{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, nn("good-binding"), &rbacv1.RoleBinding{})).To(gomega.Succeed())
	err = spoke.Get(ctx, nn("bad-binding"), &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "failed binding was created: %v", err)
}

func TestMissingRunnerClusterRoleDoesNotExposeLocalQueue(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubLQ(ns, "pipelines-queue", "lq-1", DefaultSpokeClusterQueue, ""),
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
	)
	spoke := newClient(t,
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: BuildRunnerClusterRoleName}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: IntegrationRunnerClusterRoleName}},
	)
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring(IntegrationRunnerJobsClusterRoleName))
	err = spoke.Get(ctx, nn("build-pipeline-comp"), &corev1.ServiceAccount{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "identity copied without ClusterRole: %v", err)
	err = spoke.Get(ctx, types.NamespacedName{Name: "pipelines-queue", Namespace: ns}, &LocalQueue{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "LocalQueue exposed without ClusterRole: %v", err)
}

func TestLocalQueueCreatedAfterIdentities(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubLQ(ns, "pipelines-queue", "lq-1", DefaultSpokeClusterQueue, ""),
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
	)
	rec := &recordingClient{Client: newSpokeClient(t)}
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: rec}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	saAt, lqAt := -1, -1
	for i, item := range rec.created {
		if strings.Contains(item, "ServiceAccount") && strings.Contains(item, "build-pipeline-comp") {
			saAt = i
		}
		if strings.Contains(item, "LocalQueue") {
			lqAt = i
		}
	}
	g.Expect(saAt).To(gomega.BeNumerically(">=", 0))
	g.Expect(lqAt).To(gomega.BeNumerically(">", saAt))
}

func TestGCDeletesIneligibleIdentityWhileHubObjectRemains(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	binding := runnerBinding("custom-binding", "rb-custom",
		clusterRoleRef(BuildRunnerClusterRoleName),
		saSubject("custom-task-sa"))
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("custom-task-sa", "sa-custom"),
		binding,
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	got := &rbacv1.RoleBinding{}
	g.Expect(hub.Get(ctx, nn("custom-binding"), got)).To(gomega.Succeed())
	got.RoleRef = clusterRoleRef("konflux-maintainer-user-actions")
	g.Expect(hub.Update(ctx, got)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	err := spoke.Get(ctx, nn("custom-task-sa"), &corev1.ServiceAccount{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "ineligible ServiceAccount kept: %v", err)
	err = spoke.Get(ctx, nn("custom-binding"), &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "ineligible RoleBinding kept: %v", err)
	g.Expect(hub.Get(ctx, nn("custom-task-sa"), &corev1.ServiceAccount{})).To(gomega.Succeed())
}

func TestGCKeepsIdentityWhenTenantLabelRemoved(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
	)
	spoke := newSpokeClient(t)
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	stored := &corev1.Namespace{}
	g.Expect(hub.Get(ctx, types.NamespacedName{Name: ns}, stored)).To(gomega.Succeed())
	delete(stored.Labels, "konflux-ci.dev/type")
	g.Expect(hub.Update(ctx, stored)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, nn("build-pipeline-comp"), &corev1.ServiceAccount{})).To(gomega.Succeed())
}

func TestSyncRoleBindingReplaceToleratesAlreadyExistsRace(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	hubID := "hub-1"

	existing := runnerBinding("binding", "rb-old",
		clusterRoleRef(BuildRunnerClusterRoleName), saSubject("build-pipeline-comp"))
	existing.Annotations = ownershipAnnotations(hubID, AnnotationSourceRoleBindingUID, "rb-old")

	desired := runnerBinding("binding", "rb-new",
		clusterRoleRef(IntegrationRunnerClusterRoleName), saSubject("build-pipeline-comp"))
	current := desired.DeepCopy()
	current.Annotations = ownershipAnnotations(hubID, AnnotationSourceRoleBindingUID, "rb-new")

	getCalls := 0
	spoke := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context,
				c client.WithWatch,
				key client.ObjectKey,
				obj client.Object,
				opts ...client.GetOption,
			) error {
				getCalls++
				switch getCalls {
				case 1:
					*(obj.(*rbacv1.RoleBinding)) = *existing.DeepCopy()
					return nil
				case 2:
					return apierrors.NewNotFound(rbacv1.Resource("rolebindings"), key.Name)
				default:
					*(obj.(*rbacv1.RoleBinding)) = *current.DeepCopy()
					return nil
				}
			},
			Delete: func(
				ctx context.Context,
				c client.WithWatch,
				obj client.Object,
				opts ...client.DeleteOption,
			) error {
				return nil
			},
			Create: func(
				ctx context.Context,
				c client.WithWatch,
				obj client.Object,
				opts ...client.CreateOption,
			) error {
				return apierrors.NewAlreadyExists(rbacv1.Resource("rolebindings"), obj.GetName())
			},
		}).Build()

	s := &Syncer{
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: hubID, Logger: logr.Discard()},
	}
	spokeTarget := s.Spokes[0]
	g.Expect(s.ensureSpokeRoleBinding(ctx, logr.Discard(), spokeTarget, hubID, ns, desired)).
		To(gomega.Succeed())

	got := &rbacv1.RoleBinding{}
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "binding", Namespace: ns}, got)).
		To(gomega.Succeed())
	g.Expect(got.RoleRef.Name).To(gomega.Equal(IntegrationRunnerClusterRoleName))
	g.Expect(got.Annotations[AnnotationSourceRoleBindingUID]).To(gomega.Equal("rb-new"))
}

func TestSyncServiceAccountCreateToleratesAlreadyExistsRace(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := identityTestNS
	hubID := "hub-1"
	desired := hubServiceAccount("build-pipeline-comp", "sa-comp")
	current := desired.DeepCopy()
	current.Annotations = ownershipAnnotations(hubID, AnnotationSourceServiceAccountUID, "sa-comp")

	getCalls := 0
	spoke := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context,
				c client.WithWatch,
				key client.ObjectKey,
				obj client.Object,
				opts ...client.GetOption,
			) error {
				getCalls++
				switch getCalls {
				case 1:
					return apierrors.NewNotFound(corev1.Resource("serviceaccounts"), key.Name)
				default:
					*(obj.(*corev1.ServiceAccount)) = *current.DeepCopy()
					return nil
				}
			},
			Create: func(
				ctx context.Context,
				c client.WithWatch,
				obj client.Object,
				opts ...client.CreateOption,
			) error {
				return apierrors.NewAlreadyExists(corev1.Resource("serviceaccounts"), obj.GetName())
			},
		}).Build()

	s := &Syncer{
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: hubID, Logger: logr.Discard()},
	}
	spokeTarget := s.Spokes[0]
	g.Expect(s.ensureSpokeServiceAccount(ctx, logr.Discard(), spokeTarget, hubID, ns, desired, nil)).
		To(gomega.Succeed())
	g.Expect(getCalls).To(gomega.Equal(2))
}

func TestSelectRejectsInvalidSubjectSets(t *testing.T) {
	g := gomega.NewWithT(t)
	ns := identityTestNS
	sas := []corev1.ServiceAccount{
		*hubServiceAccount("custom-task-sa", "sa-custom"),
	}
	rbs := []rbacv1.RoleBinding{
		*runnerBinding("empty", "rb-empty", clusterRoleRef(BuildRunnerClusterRoleName)),
		*runnerBinding("blank", "rb-blank", clusterRoleRef(BuildRunnerClusterRoleName),
			rbacv1.Subject{Kind: "ServiceAccount", Name: "", Namespace: ns}),
		*runnerBinding("default", "rb-default", clusterRoleRef(BuildRunnerClusterRoleName),
			saSubject(DefaultServiceAccountName)),
		*runnerBinding("cross-namespace", "rb-cross", clusterRoleRef(BuildRunnerClusterRoleName),
			rbacv1.Subject{Kind: "ServiceAccount", Name: "custom-task-sa", Namespace: "other"}),
	}

	gotSAs, gotRBs, problems := selectPipelineIdentities(ns, sas, nil, rbs)
	g.Expect(gotSAs).To(gomega.BeEmpty())
	g.Expect(gotRBs).To(gomega.BeEmpty())
	g.Expect(problems).To(gomega.BeEmpty())
}

func TestSelectRejectsUnexpectedRoleRefKind(t *testing.T) {
	g := gomega.NewWithT(t)
	ns := identityTestNS
	sas := []corev1.ServiceAccount{
		*hubServiceAccount("custom-task-sa", "sa-custom"),
	}
	rbs := []rbacv1.RoleBinding{
		*runnerBinding("unexpected-kind", "rb-unexpected",
			rbacv1.RoleRef{
				APIGroup: "rbac.authorization.k8s.io",
				Kind:     "ClusterRoleBinding",
				Name:     "unexpected-role",
			},
			saSubject("custom-task-sa")),
	}

	gotSAs, gotRBs, problems := selectPipelineIdentities(ns, sas, nil, rbs)
	g.Expect(gotSAs).To(gomega.BeEmpty())
	g.Expect(gotRBs).To(gomega.BeEmpty())
	g.Expect(problems).To(gomega.BeEmpty())
}

type recordingClient struct {
	client.Client
	created []string
}

func (r *recordingClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	r.created = append(r.created, fmt.Sprintf("%T/%s", obj, obj.GetName()))
	return r.Client.Create(ctx, obj, opts...)
}

func namesOfSA(items []corev1.ServiceAccount) []string {
	out := make([]string, 0, len(items))
	for i := range items {
		out = append(out, items[i].Name)
	}
	return out
}

func namesOfRB(items []rbacv1.RoleBinding) []string {
	out := make([]string, 0, len(items))
	for i := range items {
		out = append(out, items[i].Name)
	}
	return out
}
