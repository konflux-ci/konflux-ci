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

package rbac

import (
	"context"
	"testing"

	. "github.com/onsi/gomega"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
)

func TestStripLegacyControllerOwnerRefs(t *testing.T) {
	expected := legacyControllerOwner{
		Kind:      legacyBuildServiceKind,
		Name:      "konflux-build-service",
		Component: string(manifests.BuildService),
	}
	liveOwner := &konfluxv1alpha1.KonfluxRBAC{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "rbac-uid"},
	}

	t.Run("strips expected legacy controller", func(t *testing.T) {
		g := NewWithT(t)
		legacy := metav1.OwnerReference{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       expected.Kind,
			Name:       expected.Name,
			UID:        "legacy-uid",
			Controller: ptr.To(true),
		}
		ours := metav1.OwnerReference{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       crKind,
			Name:       CRName,
			UID:        liveOwner.UID,
			Controller: ptr.To(true),
		}
		kept, stripped, err := stripLegacyControllerOwnerRefs([]metav1.OwnerReference{legacy, ours}, expected, liveOwner)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(stripped).To(HaveLen(1))
		g.Expect(stripped[0].Name).To(Equal(expected.Name))
		g.Expect(kept).To(HaveLen(1))
		g.Expect(kept[0].UID).To(Equal(liveOwner.UID))
	})

	t.Run("strips stale same-name KonfluxRBAC controller with different UID", func(t *testing.T) {
		g := NewWithT(t)
		stale := metav1.OwnerReference{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       crKind,
			Name:       CRName,
			UID:        types.UID("old-rbac-uid"),
			Controller: ptr.To(true),
		}
		kept, stripped, err := stripLegacyControllerOwnerRefs([]metav1.OwnerReference{stale}, expected, liveOwner)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(stripped).To(HaveLen(1))
		g.Expect(stripped[0].UID).To(Equal(types.UID("old-rbac-uid")))
		g.Expect(kept).To(BeEmpty())
	})

	t.Run("strips same-name KonfluxRBAC controller with mismatched APIVersion", func(t *testing.T) {
		g := NewWithT(t)
		staleAPI := metav1.OwnerReference{
			APIVersion: "konflux.konflux-ci.dev/v1beta1",
			Kind:       crKind,
			Name:       CRName,
			UID:        liveOwner.UID,
			Controller: ptr.To(true),
		}
		kept, stripped, err := stripLegacyControllerOwnerRefs([]metav1.OwnerReference{staleAPI}, expected, liveOwner)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(stripped).To(HaveLen(1))
		g.Expect(kept).To(BeEmpty())
	})

	t.Run("rejects legacy controller with mismatched APIVersion", func(t *testing.T) {
		g := NewWithT(t)
		legacy := metav1.OwnerReference{
			APIVersion: "konflux.konflux-ci.dev/v1beta1",
			Kind:       expected.Kind,
			Name:       expected.Name,
			UID:        "legacy-uid",
			Controller: ptr.To(true),
		}
		_, _, err := stripLegacyControllerOwnerRefs([]metav1.OwnerReference{legacy}, expected, liveOwner)
		g.Expect(err).To(HaveOccurred())
		g.Expect(err.Error()).To(ContainSubstring("APIVersion"))
	})

	t.Run("keeps non-controller refs", func(t *testing.T) {
		g := NewWithT(t)
		nonController := metav1.OwnerReference{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "SomethingElse",
			Name:       "other",
			UID:        "other-uid",
			Controller: ptr.To(false),
		}
		kept, stripped, err := stripLegacyControllerOwnerRefs([]metav1.OwnerReference{nonController}, expected, liveOwner)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(stripped).To(BeEmpty())
		g.Expect(kept).To(Equal([]metav1.OwnerReference{nonController}))
	})

	t.Run("rejects unexpected controller owner", func(t *testing.T) {
		g := NewWithT(t)
		foreign := metav1.OwnerReference{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxInfo",
			Name:       "konflux-info",
			UID:        "foreign-uid",
			Controller: ptr.To(true),
		}
		_, _, err := stripLegacyControllerOwnerRefs([]metav1.OwnerReference{foreign}, expected, liveOwner)
		g.Expect(err).To(HaveOccurred())
		g.Expect(err.Error()).To(ContainSubstring("unexpected controller owner"))
	})
}

func TestValidateStrippedLegacyOwners(t *testing.T) {
	expected := legacyControllerOwner{
		Kind:      legacyBuildServiceKind,
		Name:      "konflux-build-service",
		Component: string(manifests.BuildService),
	}
	scheme := runtime.NewScheme()
	g := NewWithT(t)
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(Succeed())

	legacyUID := types.UID("build-uid")
	legacyCR := &konfluxv1alpha1.KonfluxBuildService{
		ObjectMeta: metav1.ObjectMeta{Name: expected.Name, UID: legacyUID},
	}
	legacyRef := metav1.OwnerReference{
		APIVersion: konfluxv1alpha1.GroupVersion.String(),
		Kind:       expected.Kind,
		Name:       expected.Name,
		UID:        legacyUID,
		Controller: ptr.To(true),
	}
	child := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "appstudio-pipelines-runner",
			Labels: map[string]string{constant.KonfluxComponentLabel: string(manifests.BuildService)},
		},
	}

	t.Run("accepts matching component label and live legacy UID", func(t *testing.T) {
		g := NewWithT(t)
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(legacyCR).Build()
		g.Expect(validateStrippedLegacyOwners(context.Background(), c, child, expected, []metav1.OwnerReference{legacyRef})).
			To(Succeed())
	})

	t.Run("rejects mismatched component label", func(t *testing.T) {
		g := NewWithT(t)
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(legacyCR).Build()
		bad := child.DeepCopy()
		bad.Labels[constant.KonfluxComponentLabel] = string(manifests.RBAC)
		err := validateStrippedLegacyOwners(context.Background(), c, bad, expected, []metav1.OwnerReference{legacyRef})
		g.Expect(err).To(HaveOccurred())
		g.Expect(err.Error()).To(ContainSubstring("component label"))
	})

	t.Run("rejects mismatched legacy UID when owner CR exists", func(t *testing.T) {
		g := NewWithT(t)
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(legacyCR).Build()
		staleRef := legacyRef
		staleRef.UID = "other-uid"
		err := validateStrippedLegacyOwners(context.Background(), c, child, expected, []metav1.OwnerReference{staleRef})
		g.Expect(err).To(HaveOccurred())
		g.Expect(err.Error()).To(ContainSubstring("UID"))
	})

	t.Run("allows kind/name match when legacy CR is missing", func(t *testing.T) {
		g := NewWithT(t)
		c := fake.NewClientBuilder().WithScheme(scheme).Build()
		g.Expect(validateStrippedLegacyOwners(context.Background(), c, child, expected, []metav1.OwnerReference{legacyRef})).
			To(Succeed())
	})

	t.Run("skips component/UID checks when only stale KonfluxRBAC refs are stripped", func(t *testing.T) {
		g := NewWithT(t)
		c := fake.NewClientBuilder().WithScheme(scheme).Build()
		staleRBAC := metav1.OwnerReference{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       crKind,
			Name:       CRName,
			UID:        "old-rbac-uid",
			Controller: ptr.To(true),
		}
		unlabeled := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "appstudio-pipelines-runner"}}
		g.Expect(validateStrippedLegacyOwners(context.Background(), c, unlabeled, expected, []metav1.OwnerReference{staleRBAC})).
			To(Succeed())
	})
}
