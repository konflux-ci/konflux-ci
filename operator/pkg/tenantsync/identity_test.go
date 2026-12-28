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
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{"batch"},
			Resources: []string{"jobs"},
			Verbs:     []string{"create", "get"},
		}},
	}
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

	gotSAs, gotRoles, gotRBs := selectPipelineIdentities(sas, roles, rbs)
	g.Expect(namesOfSA(gotSAs)).To(gomega.ConsistOf(
		"build-pipeline-comp", "custom-task-sa", IntegrationRunnerServiceAccountName))
	g.Expect(namesOfRole(gotRoles)).To(gomega.ConsistOf(IntegrationRunnerJobsRoleName))
	g.Expect(namesOfRB(gotRBs)).To(gomega.ConsistOf(
		"konflux-pipelines-runner-bindings",
		IntegrationRunnerServiceAccountName,
		IntegrationRunnerJobsRoleName))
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
	spoke := newClient(t)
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

	var role rbacv1.Role
	g.Expect(spoke.Get(ctx, nn(IntegrationRunnerJobsRoleName), &role)).To(gomega.Succeed())
	g.Expect(role.Rules).To(gomega.Equal(jobsRole("role-jobs").Rules))
	g.Expect(role.Annotations[AnnotationSourceRoleUID]).To(gomega.Equal("role-jobs"))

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
	spoke := newClient(t)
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

	g.Expect(hub.Get(ctx, types.NamespacedName{Name: binding.Name, Namespace: ns}, got)).To(gomega.Succeed())
	got.RoleRef = clusterRoleRef(IntegrationRunnerClusterRoleName)
	g.Expect(hub.Update(ctx, got)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: binding.Name, Namespace: ns}, &spokeRB)).To(gomega.Succeed())
	g.Expect(spokeRB.RoleRef.Name).To(gomega.Equal(IntegrationRunnerClusterRoleName))
	g.Expect(spokeRB.Annotations[AnnotationSourceRoleBindingUID]).To(gomega.Equal("rb-build"))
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
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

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
}

func TestSyncLeavesUnmanagedServiceAccountAlone(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := "tenant-a"
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS(ns, "ns-uid"),
		hubServiceAccount("build-pipeline-comp", "sa-comp"),
	)
	unmanaged := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "build-pipeline-comp",
			Namespace: ns,
			Labels:    map[string]string{"keep": "yes"},
		},
	}
	spoke := newClient(t, unmanaged)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var got corev1.ServiceAccount
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "build-pipeline-comp", Namespace: ns}, &got)).To(gomega.Succeed())
	g.Expect(got.Annotations[AnnotationManagedBy]).To(gomega.BeEmpty())
	g.Expect(got.Labels).To(gomega.HaveKeyWithValue("keep", "yes"))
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
	spoke := newClient(t)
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
	spoke := newClient(t)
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

func namesOfSA(items []corev1.ServiceAccount) []string {
	out := make([]string, 0, len(items))
	for i := range items {
		out = append(out, items[i].Name)
	}
	return out
}

func namesOfRole(items []rbacv1.Role) []string {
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
